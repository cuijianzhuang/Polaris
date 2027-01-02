package panel

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/license"
	"github.com/cuijianzhuang/polaris/internal/mailer"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Sign-in by e-mail: with SMTP configured, /u offers "e-mail me a code".
// A 6-digit code (kept hashed in the shared ephemeral store, 10 minutes, 5
// tries) signs the user in; with portal_email_register on, an address with
// no account gets a new one (a trial plan, or nothing until they buy).
// Signed-in users can bind or change their address the same way. Answers
// never say whether an address has an account.

const (
	mailCodeTTL      = 10 * time.Minute
	mailCodeTries    = 5
	mailCodeCooldown = 60 * time.Second
	mailCodesPerDay  = 10
)

type mailCode struct {
	Hash   string    `json:"h"`
	Tries  int       `json:"t"`
	Sent   time.Time `json:"s"`
	UserID string    `json:"u,omitempty"` // bind: the signed-in user
}

// Only a verified address may locate an account (User.EmailVerified):
// the optional address typed into password registration is unverified
// contact information, so it must not sign anyone in, receive a reset
// code, or block the mailbox owner's own registration. Every e-mail
// sign-in / reset lookup goes through these helpers; LOWER(email)
// keeps legacy mixed-case rows (SSO stored the provider's spelling)
// reachable.

// errEmailAmbiguous reports several verified holders of one address —
// only possible from before EmailVerified existed, when duplicates
// were grandfathered. Like case-duplicate usernames, sign-in fails
// closed rather than picking one; an admin clears the address from
// all but one account to resolve it.
var errEmailAmbiguous = errors.New("邮箱对应多个账号")

// verifiedEmailCount counts accounts addr may locate.
func verifiedEmailCount(db *gorm.DB, addr string) int64 {
	var n int64
	db.Model(&store.User{}).Where("LOWER(email) = ? AND email_verified = ? AND is_service = ?", addr, true, false).Count(&n)
	return n
}

// userByVerifiedEmail resolves addr to the one account it may sign
// in: errEmailAmbiguous when several verified holders exist,
// gorm.ErrRecordNotFound when none does.
func userByVerifiedEmail(db *gorm.DB, addr string) (*store.User, error) {
	var us []store.User
	if err := db.Where("LOWER(email) = ? AND email_verified = ? AND is_service = ?", addr, true, false).Limit(2).Find(&us).Error; err != nil {
		return nil, err
	}
	switch len(us) {
	case 0:
		return nil, gorm.ErrRecordNotFound
	case 1:
		return &us[0], nil
	default:
		return nil, errEmailAmbiguous
	}
}

// clearUnverifiedEmailHolders removes addr from accounts that hold it
// unverified (except exceptID): a caller who just proved mailbox
// ownership — mail registration, the bind flow, SSO's verified claim
// — takes the address over, and an unproven claim must not keep
// receiving the owner's notifications or shadow the verified row.
// Runs inside the caller's transaction, under lockAccountBindings.
func clearUnverifiedEmailHolders(tx *gorm.DB, addr, exceptID string) error {
	q := tx.Model(&store.User{}).Where("LOWER(email) = ? AND email_verified = ?", addr, false)
	if exceptID != "" {
		q = q.Where("id <> ?", exceptID)
	}
	return q.Updates(map[string]any{"email": "", "email_verified": false}).Error
}

func mailFP(addr string) string {
	if addr == "" {
		return ""
	}
	h := sha256.Sum256([]byte("mail:" + addr))
	return hex.EncodeToString(h[:8])
}

func mailKey(purpose, addr string) string {
	h := sha256.Sum256([]byte(addr))
	return "mailcode:" + purpose + ":" + hex.EncodeToString(h[:16])
}

// codeHash HMACs the code under a key derived from the panel secret:
// a 6-digit code is low-entropy, so a bare hash of it could be
// brute-forced offline if the ephemeral store ever leaked.
func (s *Server) codeHash(addr, code string) string {
	m := hmac.New(sha256.New, s.codeKey)
	m.Write([]byte(addr + "\x00" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) mailLoginOn() bool { return s.mailOn() }

func (s *Server) mailRegisterOn() bool {
	return s.mailOn() && s.st.GetSetting("portal_email_register", "false") == "true"
}

// registerDomainOK applies register_email_domains (comma separated, empty =
// any).
func (s *Server) registerDomainOK(addr string) bool {
	list := strings.TrimSpace(s.st.GetSetting("register_email_domains", ""))
	if list == "" {
		return true
	}
	domain := addr[strings.LastIndex(addr, "@")+1:]
	return slices.ContainsFunc(strings.FieldsFunc(strings.ToLower(list), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }), func(d string) bool {
		d = strings.TrimPrefix(d, "@")
		return domain == d
	})
}

// countDaily counts one use of key within 24 hours and reports whether it
// stays within limit.
func (s *Server) countDaily(key string, limit int) bool {
	return s.countWindow(key, limit, 24*time.Hour)
}

// countWindow counts one use of key in a fixed window that starts at its
// first use; false once limit is reached.
func (s *Server) countWindow(key string, limit int, window time.Duration) bool {
	var n int
	ok := false
	if s.eph.update(key, &n, func() ephAction {
		if n >= limit {
			return ephKeep
		}
		n++
		ok = true
		return ephSave
	}) {
		return ok
	}
	return limit > 0 && s.eph.put(key, 1, window) == nil
}

func randomCode() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	return fmt.Sprintf("%06d", n.Int64())
}

// portalMailCode: POST /u/email/code {email, purpose: login|register|bind}.
func (s *Server) portalMailCode(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	if !s.mailLoginOn() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "邮箱登录暂未开放"})
		return
	}
	var req struct {
		Email   string `json:"email"`
		Purpose string `json:"purpose"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	addr := mailer.Normalize(req.Email)
	if addr == "" {
		badRequest(c, errors.New("请填写正确的邮箱地址"))
		return
	}
	if !s.mailCodeLimit.Allow(clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "操作太频繁，请稍后再试"})
		return
	}
	purpose, userID := "login", ""
	if req.Purpose == "register" {
		if !s.mailRegisterOn() {
			c.JSON(http.StatusForbidden, gin.H{"error": "注册暂未开放，已有账号可继续登录", "code": "registration_closed"})
			return
		}
		purpose = "register"
	} else if req.Purpose == "login" {
		purpose = "signin"
	} else if req.Purpose == "reset" {
		// Password reset (userpassword.go): the code only ever goes to
		// an address that has an account, but the answer stays the same
		// either way.
		purpose = mailPurposeReset
	} else if req.Purpose == "setpw" {
		// Setting a first sign-in password: the code goes to the
		// signed-in user's own bound address, nowhere else.
		u := s.portalUser(c)
		if u == nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
			return
		}
		if u.Email == "" || addr != u.Email {
			badRequest(c, errors.New("请使用账号绑定的邮箱接收验证码"))
			return
		}
		purpose, userID = mailPurposeSetPW+":"+u.ID, u.ID
	} else if req.Purpose != "" && req.Purpose != "bind" {
		badRequest(c, errors.New("无效的验证码用途"))
		return
	}
	if req.Purpose == "bind" {
		u := s.portalUser(c)
		if u == nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
			return
		}
		// Disclose account conflicts only after proof of mailbox ownership.
		// The send response must not reveal whether another account has a plan.
		purpose, userID = "bind:"+u.ID, u.ID
	}
	key := mailKey(purpose, addr)
	var prev mailCode
	if s.eph.get(key, &prev) && time.Since(prev.Sent) < mailCodeCooldown {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": fmt.Sprintf("验证码已发送，请 %d 秒后再试", int((mailCodeCooldown-time.Since(prev.Sent)).Seconds())+1)})
		return
	}
	// Who may get a login code: an existing account, or anyone when sign-up
	// is open (and the domain allowed). Others get the same answer and no
	// mail, so the form does not reveal who has an account.
	send := userID != ""
	if !send {
		// Only a verified holder counts as "has an account": an
		// unverified claim (password registration) gets no login or
		// reset code, and does not stop the owner registering.
		n := verifiedEmailCount(s.st.DB, addr)
		if purpose == mailPurposeReset {
			// A reset code for an address without an account would be a
			// password for nobody: never send, answer unchanged.
			send = n > 0
		} else {
			send = n > 0 || (purpose != "signin" && s.mailRegisterOn() && s.registerDomainOK(addr))
		}
	}
	res := gin.H{"ok": true, "ttl": int(mailCodeTTL.Seconds()), "cooldown": int(mailCodeCooldown.Seconds())}
	// The cooldown and the daily cap apply whether or not a mail goes out:
	// a 429 only for real accounts would tell them apart.
	h := sha256.Sum256([]byte(addr))
	if !s.countDaily("maildaily:"+hex.EncodeToString(h[:16]), mailCodesPerDay) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "这个邮箱今天收到的验证码太多了，请明天再试"})
		return
	}
	if !send {
		// A placeholder no code matches, so verifying answers alike too.
		if err := s.eph.put(key, mailCode{Hash: "none", Sent: time.Now()}, mailCodeTTL); err != nil {
			serverError(c, err)
			return
		}
		c.JSON(http.StatusOK, res)
		return
	}
	code := randomCode()
	if err := s.eph.put(key, mailCode{Hash: s.codeHash(addr, code), Sent: time.Now(), UserID: userID}, mailCodeTTL); err != nil {
		serverError(c, err)
		return
	}
	title := "登录验证码"
	if purpose == "register" {
		title = "注册验证码"
	}
	if purpose == mailPurposeReset {
		title = "重置密码验证码"
	}
	if strings.HasPrefix(purpose, mailPurposeSetPW+":") {
		title = "设置密码验证码"
	} else if userID != "" {
		title = "绑定邮箱验证码"
	}
	plain, body := s.mailCodeBody(title, code)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	if err := s.sendMail(ctx, addr, title+" "+code, plain, body); err != nil {
		var gone mailCode
		s.eph.take(key, &gone)
		s.log.Warn("login code mail", "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "邮件发送失败，请稍后再试或联系管理员"})
		return
	}
	c.JSON(http.StatusOK, res)
}

// checkMailCode spends one try of the code for addr; true when it matches
// (the code is then used up).
func (s *Server) checkMailCode(purpose, addr, code string) error {
	code = strings.TrimSpace(code)
	key := mailKey(purpose, addr)
	var mc mailCode
	ok := false
	found := s.eph.update(key, &mc, func() ephAction {
		if subtle.ConstantTimeCompare([]byte(mc.Hash), []byte(s.codeHash(addr, code))) == 1 {
			ok = true
			return ephDelete
		}
		mc.Tries++
		if mc.Tries >= mailCodeTries {
			return ephDelete
		}
		return ephSave
	})
	switch {
	case !found:
		return errors.New("验证码已失效，请重新获取")
	case !ok && mc.Tries >= mailCodeTries:
		return errors.New("验证码错误次数太多，请重新获取")
	case !ok:
		return fmt.Errorf("验证码不正确（还能试 %d 次）", mailCodeTries-mc.Tries)
	}
	return nil
}

// portalMailVerify: POST /u/email/verify {email, code, purpose}. Login
// signs in (or registers); bind sets the signed-in user's address.
func (s *Server) portalMailVerify(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	if !s.mailLoginOn() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "邮箱登录暂未开放"})
		return
	}
	var req struct {
		Email       string `json:"email"`
		Code        string `json:"code"`
		Purpose     string `json:"purpose"`
		Username    string `json:"username"`
		NewPassword string `json:"newPassword"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	addr := mailer.Normalize(req.Email)
	if addr == "" {
		badRequest(c, errors.New("请填写正确的邮箱地址"))
		return
	}
	if !s.mailCodeLimit.Allow(clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "操作太频繁，请稍后再试"})
		return
	}
	if req.Purpose == "bind" {
		s.portalMailBind(c, addr, req.Code)
		return
	}
	if req.Purpose == "reset" {
		s.portalPasswordReset(c, addr, req.Code, req.NewPassword)
		return
	}
	purpose := "login" // Compatibility for existing API callers.
	if req.Purpose == "register" {
		if !s.mailRegisterOn() {
			c.JSON(http.StatusForbidden, gin.H{"error": "注册暂未开放，已有账号可继续登录", "code": "registration_closed"})
			return
		}
		purpose = "register"
		// The username is part of the registration form: reject a bad
		// one before the code is spent on it.
		if err := validateUsername(strings.TrimSpace(req.Username)); err != nil {
			badRequest(c, err)
			return
		}
	} else if req.Purpose == "login" {
		purpose = "signin"
	} else if req.Purpose != "" {
		badRequest(c, errors.New("无效的验证码用途"))
		return
	}
	if err := s.checkMailCode(purpose, addr, req.Code); err != nil {
		badRequest(c, err)
		return
	}
	var u store.User
	created := false
	if found, err := userByVerifiedEmail(s.st.DB, addr); err != nil {
		if errors.Is(err, errEmailAmbiguous) {
			s.log.Warn("mail sign-in blocked: address verified on several accounts", "email", addr)
			badRequest(c, errors.New("这个邮箱没有绑定账号"))
			return
		}
		if purpose == "signin" || !s.mailRegisterOn() || !s.registerDomainOK(addr) {
			badRequest(c, errors.New("这个邮箱没有绑定账号"))
			return
		}
		nu, err := s.registerByMail(addr, strings.TrimSpace(req.Username), clientIP(c.Request))
		if err != nil {
			badRequest(c, err)
			return
		}
		u, created = *nu, true
	} else {
		u = *found
	}
	tok, err := s.issuePortalMailToken(&u, c)
	if err != nil {
		serverError(c, err)
		return
	}
	s.setPortalCookie(c, tok, int(portalSessionTTL.Seconds()))
	s.audit("mail:"+u.Username, "user.portal_login", u.Username, "email", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true, "created": created})
}

func (s *Server) portalMailBind(c *gin.Context, addr, code string) {
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请重新登录"})
		return
	}
	if err := s.checkMailCode("bind:"+u.ID, addr, code); err != nil {
		badRequest(c, err)
		return
	}
	mode := s.portalSessionMode(c)
	var kept store.User
	if err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAccountBindings(tx); err != nil {
			return err
		}
		var otherIDs []string
		if err := tx.Model(&store.User{}).Where("LOWER(email) = ?", addr).Pluck("id", &otherIDs).Error; err != nil {
			return err
		}
		users, err := lockBindingUsers(tx, append(otherIDs, u.ID)...)
		if err != nil {
			return err
		}
		current := users[u.ID]
		if err = bindingSession(tx, s.portalClaims(c), current); err != nil {
			return err
		}
		plan, err := planVerifiedMailBinding(tx, current, addr)
		if err != nil {
			return err
		}
		if plan.Retire.ID != "" {
			kept, err = s.applyAccountBinding(tx, plan)
			return err
		}
		kept = plan.Keep
		// The code proved ownership: the address is verified from
		// here, including when it is the account's own previously
		// unverified registration address being confirmed.
		if err = tx.Model(&store.User{}).Where("id = ?", kept.ID).
			Updates(map[string]any{"email": addr, "email_verified": true}).Error; err != nil {
			return err
		}
		return s.queueUserEvent(tx, "user.updated", &kept, map[string]any{"via": "portal", "email": addr})
	}); err != nil {
		bindingError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, &kept), "user.email_bound", kept.Username, addr, clientIP(c.Request))
	s.wakeBusinessEvents()
	// A session made from the old address would end: renew it, keeping
	// the sign-in mode it started with.
	tok, err := s.issuePortalTokenMode(&kept, mode, c)
	if err != nil {
		serverError(c, err)
		return
	}
	s.setPortalCookie(c, tok, int(portalSessionTTL.Seconds()))
	c.JSON(http.StatusOK, gin.H{"ok": true, "email": addr})
}

// createRegisteredUser is the shared tail of every self-service
// registration (e-mail, password, later GitHub): inside the caller's
// transaction, with the account row prepared, it applies the trial
// plan — or leaves the account expired until a plan is bought — and
// queues the registration event. trialID is passed in because the
// store's SQLite pool has a single connection: nothing inside the
// transaction may touch the store outside the transaction.
func (s *Server) createRegisteredUser(tx *gorm.DB, u *store.User, via, trialID string) error {
	now := time.Now().UTC()
	if trialID != "" {
		p, err := loadPlan(tx, trialID)
		if err != nil {
			return errors.New("试用套餐不存在，请联系管理员")
		}
		if err := tx.Create(u).Error; err != nil {
			return registeredCreateError(err)
		}
		if _, err := applyPlan(tx, u, p, false, now); err != nil {
			return err
		}
		u.Status = computeStatus(u, now)
		if err := tx.Model(&store.User{}).Where("id = ?", u.ID).Update("status", u.Status).Error; err != nil {
			return err
		}
		return s.queueUserEvent(tx, "user.registered", u, map[string]any{"via": via, "trial": trialID})
	}
	// No trial: no service until a plan is bought.
	gone := now.Add(-time.Second)
	u.ExpireAt = &gone
	u.Status = computeStatus(u, now)
	if err := tx.Create(u).Error; err != nil {
		return registeredCreateError(err)
	}
	return s.queueUserEvent(tx, "user.registered", u, map[string]any{"via": via, "trial": trialID})
}

// registeredCreateError maps the database's own uniqueness verdict
// (the case-sensitive username index, and the LOWER(username)
// expression index behind it) to the same words the application
// check gives, so a race past checkUsernameTaken never surfaces a
// raw constraint error to a registrant.
func registeredCreateError(err error) error {
	if store.IsDuplicate(err) {
		return errors.New("该用户名已被注册，请换一个")
	}
	return err
}

// registerByMail creates the account of a new e-mail user under the
// username the registrant picked on the form: the same format,
// reserved-word and collision rules as password registration apply,
// and a taken or unusable name aborts the registration — no account
// is created under a generated substitute. A trial plan (the
// register_trial_plan setting, empty = none) is granted, the
// registration is audited and the admins are notified, mirroring the
// shop's auto-create so both faces behave alike.
func (s *Server) registerByMail(addr, username, ip string) (*store.User, error) {
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	perIP := atoiDefault(s.st.GetSetting("register_ip_daily", "3"), 3)
	if perIP > 0 && !s.countDaily("regip:"+ip, perIP) {
		return nil, errors.New("这个网络今天注册的账号太多了，请明天再试")
	}
	if max := s.license().Limit(license.LimitUsers); max > 0 {
		var cur int64
		s.st.DB.Model(&store.User{}).Where("is_service = ?", false).Count(&cur)
		if int(cur) >= max {
			return nil, errors.New("暂时无法注册，请联系管理员")
		}
	}
	if s.userCapFull() {
		return nil, errUserCap
	}
	trialID := strings.TrimSpace(s.st.GetSetting("register_trial_plan", ""))
	var u store.User
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAccountBindings(tx); err != nil {
			return err
		}
		// The code proved ownership: a verified holder blocks, an
		// unverified claim (someone typed this address into password
		// registration) is cleared and the owner registers.
		if verifiedEmailCount(tx, addr) > 0 {
			return errors.New("这个邮箱已经注册")
		}
		if err := checkUsernameTaken(tx, username); err != nil {
			return err
		}
		if err := clearUnverifiedEmailHolders(tx, addr, ""); err != nil {
			return err
		}
		u = newUser(&userReq{Username: username, Remark: "邮箱注册"})
		u.Email, u.EmailVerified, u.SelfService = addr, true, true
		return s.createRegisteredUser(tx, &u, "email", trialID)
	})
	if err != nil {
		return nil, err
	}
	s.MarkDirty("user registered", s.nodesForUsers(u.ID)...)
	s.audit("mail:"+u.Username, "user.register", u.Username, addr, ip)
	s.wakeBusinessEvents()
	s.notify(Event{Kind: "user_registered", Text: fmt.Sprintf("🆕 新用户通过邮箱注册：%s（%s）", u.Username, addr)})
	return &u, nil
}

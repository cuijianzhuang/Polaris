package panel

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OAuth registration used to create the account inside the callback,
// under a system-generated username. It now stops one step earlier:
// the verified external identity is parked in a pendingRegistration
// and the browser is sent to a "confirm your username" step on the
// face the flow started from. The account is created only when the
// visitor confirms a username, and that name goes through exactly
// the checks of every other registration path (validateUsername +
// reservedUsernames + checkUsernameTaken) — a suggested name that
// collides or is reserved is refused on the confirm page, never
// silently suffixed. Existing accounts never see the step: their
// OAuth login path is untouched.

const pendingRegistrationTTL = 30 * time.Minute

var errPendingExpired = errors.New("确认已超时，请重新用第三方账号登录")

// pendingRegistration is the parked external identity. Only the
// fields needed to finish the registration are kept; the username is
// deliberately not among them — it is what the confirm step collects.
type pendingRegistration struct {
	Via    string // "github" | "sso"
	Target string // "portal" | "panel": the face the flow started on

	GitHubID    int64
	GitHubLogin string

	ProviderID string
	Subject    string
	Login      string // IdP login name, kept for the audit trail
	Email      string // verified e-mail the SSO account will carry
}

// startPendingRegistration parks p and returns its single-use ticket.
func (s *Server) startPendingRegistration(p *pendingRegistration) (string, error) {
	key := pki.Token(24)
	if err := s.eph.put("regpending:"+key, p, pendingRegistrationTTL); err != nil {
		return "", err
	}
	return key, nil
}

// redirectPendingRegistration sends the browser to the confirm step
// of the originating face: the portal login page reads the ticket
// from the query string, the panel SPA from the URL fragment (the
// channel its OAuth results already arrive on). suggest pre-fills
// the name field; it is a hint, not a reservation.
func (s *Server) redirectPendingRegistration(c *gin.Context, st oauthState, key, suggest string) {
	if st.Target == "portal" {
		c.Redirect(http.StatusFound, portalPath+"/login?reg_pending="+url.QueryEscape(key)+"&suggest="+url.QueryEscape(suggest))
		return
	}
	c.Redirect(http.StatusFound, s.adminPageURL(c.Request, "", "reg_pending="+url.QueryEscape(key)+"&suggest="+url.QueryEscape(suggest)))
}

// confirmRegistration finishes a pending registration under the
// username the visitor chose. The name is validated against the
// peeked (not yet consumed) ticket first, so a refused name leaves
// the ticket alive for another try; the ticket is consumed
// atomically before the account is created, so a confirm cannot be
// replayed or raced into two accounts.
func (s *Server) confirmRegistration(ticket, target, username, ip string) (*store.User, *pendingRegistration, error) {
	username = strings.TrimSpace(username)
	if err := validateUsername(username); err != nil {
		return nil, nil, err
	}
	var p pendingRegistration
	if ticket == "" || !s.eph.get("regpending:"+ticket, &p) || p.Target != target {
		return nil, nil, errPendingExpired
	}
	if err := s.checkUsernameFree(username, ""); err != nil {
		return nil, nil, err
	}
	if !s.eph.take("regpending:"+ticket, &p) {
		return nil, nil, errPendingExpired
	}
	var u *store.User
	var err error
	switch p.Via {
	case "github":
		u, err = s.registerByGitHubNamed(&githubUser{ID: p.GitHubID, Login: p.GitHubLogin}, username, ip)
	case "sso":
		var prov store.SSOProvider
		if e := s.st.DB.First(&prov, "id = ?", p.ProviderID).Error; e != nil {
			err = errPendingExpired
			break
		}
		u, err = s.registerBySSONamed(&prov, p.Subject, p.Login, p.Email, username, ip)
	default:
		err = errPendingExpired
	}
	if err != nil {
		return nil, nil, err
	}
	return u, &p, nil
}

type registerConfirmReq struct {
	Ticket   string `json:"ticket"`
	Username string `json:"username"`
}

// portalRegisterConfirm: POST /u/register/confirm {ticket, username}.
// Creates the account a portal OAuth flow parked, then signs the new
// user in on the portal exactly like the direct callback did.
func (s *Server) portalRegisterConfirm(c *gin.Context) {
	if !portalWrite(c) {
		return
	}
	var req registerConfirmReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	ip := clientIP(c.Request)
	u, p, err := s.confirmRegistration(req.Ticket, "portal", req.Username, ip)
	if err != nil {
		badRequest(c, err)
		return
	}
	var tok string
	if p.Via == "sso" {
		tok, err = s.issuePortalSSOToken(u, p.ProviderID, p.Subject, c)
	} else {
		tok, err = s.issuePortalGitHubToken(u, c)
	}
	if err != nil {
		serverError(c, err)
		return
	}
	s.setPortalCookie(c, tok, int(portalSessionTTL.Seconds()))
	s.audit(p.Via+":"+u.Username, "user.portal_login", u.Username, "register-confirm", ip)
	c.JSON(http.StatusOK, gin.H{"ok": true, "created": true})
}

// panelRegisterConfirm: POST /auth/register/confirm {ticket,
// username}. The panel-face twin of portalRegisterConfirm; the
// response mirrors panelMailVerify's registration result.
func (s *Server) panelRegisterConfirm(c *gin.Context) {
	if !s.memberLoginEnabled() {
		c.JSON(http.StatusForbidden, gin.H{"error": "注册用户登录面板未开启"})
		return
	}
	var req registerConfirmReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	ip := clientIP(c.Request)
	u, _, err := s.confirmRegistration(req.Ticket, "panel", req.Username, ip)
	if err != nil {
		badRequest(c, err)
		return
	}
	tok, err := s.issueMemberToken(u, c)
	if err != nil {
		serverError(c, err)
		return
	}
	s.audit(memberActor(u), "member.login", u.Username, "register-confirm", ip)
	c.JSON(http.StatusOK, gin.H{"token": tok, "username": memberDisplayName(u), "expiresIn": int(tokenTTL.Seconds()), "created": true})
}

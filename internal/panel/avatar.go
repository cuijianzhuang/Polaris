package panel

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/mailer"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
	"github.com/gin-gonic/gin"
)

// setAvatar changes only the current account's visual preference. This
// address is never used for authentication, recovery, SMTP or notifications.
func (s *Server) setAvatar(c *gin.Context) {
	id := c.GetString("adminID")
	var model any = &store.Admin{}
	if current, ok := c.Get("tgAdmin"); ok {
		id = current.(*store.TGAdmin).ID
		model = &store.TGAdmin{}
	}
	if id == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "当前账号不支持修改头像"})
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	email := mailer.Normalize(req.Email)
	if strings.TrimSpace(req.Email) != "" && email == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写正确的邮箱地址"})
		return
	}
	if err := s.st.DB.Model(model).Where("id = ?", id).Update("avatar_email", email).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"avatarEmail": email, "avatarURL": s.avatarImageURL(email)})
}

// avatarImageURL is the same-origin avatar image URL for an email
// address ("" when the address is empty). Browsers in regions
// where gravatar.com is unreachable showed only the fallback
// initial even for accounts that have a Gravatar — the panel
// fetches the image itself (serveAvatarImage) and the browser
// only ever talks to the panel.
func (s *Server) avatarImageURL(email string) string {
	hash := sub.EmailHash(email)
	if hash == "" {
		return ""
	}
	return s.cfg.APIBase() + "/auth/avatar/" + hash
}

// gravatarBase is a test seam for serveAvatarImage's upstream.
var gravatarBase = "https://www.gravatar.com"

// serveAvatarImage streams the Gravatar image for one email hash
// through the panel. The route is public on purpose: the hash is
// not a credential — it already travels in the open inside every
// Gravatar URL — and an <img> tag cannot send the admin bearer
// token, so an authenticated route could never be loaded by the
// browser at all. The handler serves only image bytes for the
// given hash, never any account data.
func (s *Server) serveAvatarImage(c *gin.Context) {
	hash := strings.ToLower(c.Param("hash"))
	if len(hash) != 64 || !isHex(hash) {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		gravatarBase+"/avatar/"+hash+"?s=128&d=identicon&r=g", nil)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	req.Header.Set("User-Agent", "Polaris panel avatar proxy")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		c.Status(http.StatusNotFound)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || len(body) == 0 {
		c.Status(http.StatusNotFound)
		return
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		ct = "image/jpeg"
	}
	c.Header("Cache-Control", "private, max-age=3600")
	c.Data(http.StatusOK, ct, body)
}

func isHex(v string) bool {
	for _, r := range v {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return len(v) > 0
}

package sub

import (
	"crypto/sha256"
	"fmt"

	"github.com/cuijianzhuang/polaris/internal/mailer"
)

// EmailHash is Gravatar's SHA-256 email identifier (hex), or ""
// for an empty address. The hash is what avatar URLs carry — the
// email itself never appears in an avatar URL.
func EmailHash(email string) string {
	email = mailer.Normalize(email)
	if email == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(email)))
}

// AvatarURL is the Gravatar image URL for an email address. The
// panel serves avatars through its own same-origin proxy (see
// panel.serveAvatarImage); this direct URL remains for callers
// outside the panel and for tests.
func AvatarURL(email string) string {
	hash := EmailHash(email)
	if hash == "" {
		return ""
	}
	return fmt.Sprintf("https://www.gravatar.com/avatar/%s?s=128&d=identicon&r=g", hash)
}

package panel

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Every registered user may pick their own username — shop-created,
// self-registered and admin-created accounts alike. The username is
// only a label (nodes know users by id, subscriptions by token), so
// a rename changes nothing on the nodes. The name rules are the
// registration rules: validateUsername for the shape and
// checkUsernameTaken (reserved list, case-insensitive collision,
// admin cross-check) for availability, serialized by
// lockAccountBindings like every other name write.

const renameCooldown = 7 * 24 * time.Hour

// selfRenameOn reports whether users may rename their accounts.
func (s *Server) selfRenameOn() bool { return s.st.GetSetting("shop_user_rename", "true") == "true" }

// canRename reports whether u may rename itself now ("" = yes, else why not).
func (s *Server) canRename(u *store.User, now time.Time) string {
	switch {
	case u == nil || u.IsService:
		return "服务账号不能修改用户名"
	case !s.selfRenameOn():
		return "管理员未开放修改用户名"
	case u.RenamedAt != nil && now.Sub(*u.RenamedAt) < renameCooldown:
		return "用户名 7 天内只能修改一次，下次可修改时间：" + u.RenamedAt.Add(renameCooldown).In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04")
	}
	return ""
}

// renameSelf changes u's username on the user's own request.
func (s *Server) renameSelf(u *store.User, name, via string) error {
	name = strings.TrimSpace(name)
	now := time.Now()
	if why := s.canRename(u, now); why != "" {
		return errors.New(why)
	}
	if err := validateUsername(name); err != nil {
		return err
	}
	if strings.EqualFold(name, u.Username) {
		return errors.New("新用户名和当前相同")
	}
	old := u.Username
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAccountBindings(tx); err != nil {
			return err
		}
		if err := checkUsernameTakenEx(tx, name, u.ID); err != nil {
			return err
		}
		res := tx.Model(&store.User{}).Where("id = ? AND username = ?", u.ID, old).Updates(map[string]any{"username": name, "renamed_at": now})
		if res.Error != nil {
			if store.IsDuplicate(res.Error) {
				return errors.New("该用户名已被注册，请换一个")
			}
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("账号已变更，请刷新后重试")
		}
		snapshot := *u
		snapshot.Username, snapshot.RenamedAt = name, &now
		return s.queueUserEvent(tx, "user.updated", &snapshot, nil)
	})
	if err != nil {
		return err
	}
	u.Username, u.RenamedAt = name, &now
	s.audit(via+":"+old, "user.rename", name, fmt.Sprintf("%s → %s（用户自助）", old, name), "")
	s.wakeBusinessEvents()
	return nil
}

package adminsession

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
)

// 旧 Cookie 是纯 hex 随机数，旧存值可以是任意用户名。格式由 Cookie ID 区分。
const adminIDPrefix = "v1."

type UserReader interface {
	GetByID(context.Context, int64) (*adminuser.User, error)
	GetByUsername(context.Context, string) (*adminuser.User, error)
}

func adminSubject(id, version int64) string {
	return strconv.FormatInt(id, 10) + ":" + strconv.FormatInt(version, 10)
}

func (s *Store) CreateAdmin(ctx context.Context, userID, version int64) (string, error) {
	random, err := randomID()
	if err != nil {
		return "", err
	}
	id := adminIDPrefix + random
	value := adminSubject(userID, version)
	if err := s.mc.SetIndexed(ctx, s.key(id), s.key("idx:")+value, value, s.ttl); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) DestroyAdmin(ctx context.Context, id string) error {
	if strings.HasPrefix(id, adminIDPrefix) {
		return s.mc.DelIndexed(ctx, s.key(id), s.key("idx:"))
	}
	return s.Destroy(ctx, id)
}

func (s *Store) DestroyVersion(ctx context.Context, id, version int64) error {
	return s.mc.DelIndex(ctx, s.key("idx:")+adminSubject(id, version))
}

// StillActive 在签发私有资源地址时复核原会话和当前管理员状态，不续期。
func (s *Store) StillActive(ctx context.Context, id string, users UserReader, userID, version int64) bool {
	user, err := s.resolveAdmin(ctx, id, users, false)
	return err == nil && user.ID == userID && user.SessionVersion == version
}

func (s *Store) resolveAdmin(ctx context.Context, id string, users UserReader, renew bool) (*adminuser.User, error) {
	modern := strings.HasPrefix(id, adminIDPrefix)
	var value string
	var ok bool
	var err error
	if renew {
		indexPrefix := s.key("legacy-idx:")
		if modern {
			indexPrefix = s.key("idx:")
		}
		// 原子读取并续期，登出后不会被并发查询写回。
		value, ok, err = s.mc.GetIndexed(ctx, s.key(id), indexPrefix, s.ttl)
	} else {
		value, ok, err = s.mc.Get(ctx, s.key(id))
	}
	if err != nil || !ok {
		return nil, ErrNoSession
	}
	var user *adminuser.User
	var version int64
	if modern {
		idText, versionText, ok := strings.Cut(value, ":")
		userID, idErr := strconv.ParseInt(idText, 10, 64)
		var verErr error
		version, verErr = strconv.ParseInt(versionText, 10, 64)
		if !ok || idErr != nil || verErr != nil {
			return nil, ErrNoSession
		}
		user, err = users.GetByID(ctx, userID)
	} else {
		user, err = users.GetByUsername(ctx, value)
	}
	if errors.Is(err, adminuser.ErrNotFound) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("adminsession: 读取账号: %w", err)
	}
	if user.Status != 1 || user.SessionVersion != version {
		return nil, ErrNoSession
	}
	return user, nil
}

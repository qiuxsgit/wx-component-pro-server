// Package captcha 提供租户用户登录的人机验证。
package captcha

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/mojocn/base64Captcha"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

const (
	keyPrefix = "wxcp:captcha:"
	idBytes   = 16
	ttl       = 2 * time.Minute
	alphabet  = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	length    = 4
)

// ErrInvalid 表示验证码错误、已过期或已被使用。
var ErrInvalid = errors.New("captcha: 验证码无效")

// Challenge 是供前端展示的挑战。
type Challenge struct {
	Provider  string `json:"provider"`
	CaptchaID string `json:"captcha_id"`
	Image     string `json:"image"`
}

// Verifier 生成和校验一次性挑战。
type Verifier interface {
	Challenge(ctx context.Context) (Challenge, error)
	Verify(ctx context.Context, id, value, clientIP string) error
}

// Image 使用图形验证码完成验证。
type Image struct {
	mc     cache.Cache
	driver *base64Captcha.DriverString
}

var _ Verifier = (*Image)(nil)

// NewImage 构造图形验证码组件。
func NewImage(mc cache.Cache) *Image {
	driver := base64Captcha.NewDriverString(48, 140, 3, base64Captcha.OptionShowSineLine, length, alphabet, nil, nil, nil)
	return &Image{mc: mc, driver: driver}
}

// Challenge 生成 PNG 和对应的一次性验证码。
func (i *Image) Challenge(ctx context.Context) (Challenge, error) {
	var chars [length]byte
	bound := big.NewInt(int64(len(alphabet)))
	for j := range chars {
		n, err := rand.Int(rand.Reader, bound)
		if err != nil {
			return Challenge{}, fmt.Errorf("captcha.Challenge 取随机字符: %w", err)
		}
		chars[j] = alphabet[n.Int64()]
	}
	answer := string(chars[:])
	item, err := i.driver.DrawCaptcha(answer)
	if err != nil {
		return Challenge{}, fmt.Errorf("captcha.Challenge 绘制图片: %w", err)
	}

	var nonce [idBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Challenge{}, fmt.Errorf("captcha.Challenge 取随机 ID: %w", err)
	}
	id := hex.EncodeToString(nonce[:])
	if err := i.mc.Set(ctx, keyPrefix+id, answer, ttl); err != nil {
		return Challenge{}, fmt.Errorf("captcha.Challenge: %w", err)
	}

	return Challenge{
		Provider:  "image",
		CaptchaID: id,
		Image:     strings.TrimPrefix(item.EncodeB64string(), "data:image/png;base64,"),
	}, nil
}

// Verify 原子读取并删除验证码。回答错误也会消耗这次挑战。
func (i *Image) Verify(ctx context.Context, id, value, _ string) error {
	if len(id) != hex.EncodedLen(idBytes) {
		return ErrInvalid
	}
	var decoded [idBytes]byte
	if _, err := hex.Decode(decoded[:], []byte(id)); err != nil {
		return ErrInvalid
	}
	answer, ok, err := i.mc.GetDel(ctx, keyPrefix+id)
	if err != nil {
		return fmt.Errorf("captcha.Verify: %w", err)
	}
	if !ok || !strings.EqualFold(answer, value) {
		return ErrInvalid
	}
	return nil
}

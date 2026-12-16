package shadow

import (
	"fmt"
	"strings"

	"github.com/FanchangWang/seno/internal/outbound/ssr/compat/core"
)

// PickCipher 按 SSR 常见命名挑选流加密套件，并用密码派生密钥。
// SSR 只支持流密码（AEAD 属于 shadowsocks，不在这里）。
// 返回 nil cipher 表示 none/dummy（不加密）。
func PickCipher(name, password string) (Cipher, []byte, error) {
	n := strings.ToUpper(strings.TrimSpace(name))
	switch n {
	case "", "NONE", "DUMMY":
		return nil, core.Kdf(password, 16), nil
	}

	var (
		size int
		ctor func([]byte) (Cipher, error)
	)
	switch n {
	case "RC4-MD5":
		size, ctor = 16, RC4MD5
	case "AES-128-CTR":
		size, ctor = 16, AESCTR
	case "AES-192-CTR":
		size, ctor = 24, AESCTR
	case "AES-256-CTR":
		size, ctor = 32, AESCTR
	case "AES-128-CFB":
		size, ctor = 16, AESCFB
	case "AES-192-CFB":
		size, ctor = 24, AESCFB
	case "AES-256-CFB":
		size, ctor = 32, AESCFB
	case "CHACHA20":
		size, ctor = 32, ChaCha20
	case "CHACHA20-IETF":
		size, ctor = 32, Chacha20IETF
	case "XCHACHA20":
		size, ctor = 32, Xchacha20
	default:
		return nil, nil, fmt.Errorf("ssr 不支持的加密方法 %q", name)
	}
	key := core.Kdf(password, size)
	c, err := ctor(key)
	if err != nil {
		return nil, nil, err
	}
	return c, key, nil
}

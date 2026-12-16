// Package snell 是 Snell 客户端协议实现，v1/v2/v3 的 AEAD 流、
// v4/v5 的 v4 记录层、v6 的记录层均移植自 mihomo（MetaCubeX/mihomo, GPL-3.0）。
// 本包只保留客户端方向，去掉 UDP 与连接池（reuse），与需求"第一版不做 UDP"一致。
package snell

import (
	"crypto/cipher"
	cryptorand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
)

const maxLength = 0x3FFF

// ErrZeroChunk 表示记录层的零长分块（v4/v6 用它表示半关闭）。
var ErrZeroChunk = errors.New("snell: zero chunk")

// Cipher 是 AEAD 流（v1/v2/v3）使用的加密套件。
type Cipher interface {
	KeySize() int
	SaltSize() int
	Encrypter(salt []byte) (cipher.AEAD, error)
	Decrypter(salt []byte) (cipher.AEAD, error)
}

// 版本号与 mihomo transport/snell 保持一致。
const (
	Version1 = 1
	Version2 = 2
	Version3 = 3
	Version4 = 4
	Version5 = 5
	Version6 = 6
)

// ---- AEAD 流（v1/v2/v3）----
// 布局与 shadowsocks SIP004 相同：salt | [2 字节长度 + tag][载荷 + tag]...
// 区别只在密钥派生：snell 用 argon2id（见 cipher.go）。

type aeadConn struct {
	net.Conn
	cipher Cipher

	rAEAD  cipher.AEAD
	rNonce []byte
	rBuf   []byte
	rInit  bool

	wAEAD  cipher.AEAD
	wNonce []byte
}

func newAEADConn(c net.Conn, sc Cipher) (*aeadConn, error) {
	salt := make([]byte, sc.SaltSize())
	if _, err := io.ReadFull(cryptorand.Reader, salt); err != nil {
		return nil, err
	}
	if _, err := c.Write(salt); err != nil {
		return nil, err
	}
	aead, err := sc.Encrypter(salt)
	if err != nil {
		return nil, err
	}
	return &aeadConn{
		Conn:   c,
		cipher: sc,
		wAEAD:  aead,
		wNonce: make([]byte, aead.NonceSize()),
	}, nil
}

func (c *aeadConn) Read(p []byte) (int, error) {
	if len(c.rBuf) > 0 {
		n := copy(p, c.rBuf)
		c.rBuf = c.rBuf[n:]
		return n, nil
	}
	if !c.rInit {
		salt := make([]byte, c.cipher.SaltSize())
		if _, err := io.ReadFull(c.Conn, salt); err != nil {
			return 0, err
		}
		aead, err := c.cipher.Decrypter(salt)
		if err != nil {
			return 0, err
		}
		c.rAEAD = aead
		c.rNonce = make([]byte, aead.NonceSize())
		c.rInit = true
	}
	lenCt := make([]byte, 2+c.rAEAD.Overhead())
	if _, err := io.ReadFull(c.Conn, lenCt); err != nil {
		return 0, err
	}
	lenPt, err := c.rAEAD.Open(nil, c.rNonce, lenCt, nil)
	if err != nil {
		return 0, fmt.Errorf("snell 长度解密失败: %w", err)
	}
	incrementNonce(c.rNonce)
	n := int(binary.BigEndian.Uint16(lenPt))
	payload := make([]byte, n+c.rAEAD.Overhead())
	if _, err := io.ReadFull(c.Conn, payload); err != nil {
		return 0, err
	}
	pt, err := c.rAEAD.Open(nil, c.rNonce, payload, nil)
	if err != nil {
		return 0, fmt.Errorf("snell 载荷解密失败: %w", err)
	}
	incrementNonce(c.rNonce)
	c.rBuf = pt
	m := copy(p, c.rBuf)
	c.rBuf = c.rBuf[m:]
	return m, nil
}

func (c *aeadConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := minInt(len(p), maxLength)
		if err := c.writeChunk(p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (c *aeadConn) writeChunk(p []byte) error {
	var lb [2]byte
	binary.BigEndian.PutUint16(lb[:], uint16(len(p)))
	lenCt := c.wAEAD.Seal(nil, c.wNonce, lb[:], nil)
	incrementNonce(c.wNonce)
	payloadCt := c.wAEAD.Seal(nil, c.wNonce, p, nil)
	incrementNonce(c.wNonce)
	buf := make([]byte, 0, len(lenCt)+len(payloadCt))
	buf = append(buf, lenCt...)
	buf = append(buf, payloadCt...)
	_, err := c.Conn.Write(buf)
	return err
}

func incrementNonce(nonce []byte) {
	for i := range nonce {
		nonce[i]++
		if nonce[i] != 0 {
			return
		}
	}
}

// ---- 请求头与回复 ----

// WriteHeader 写 Snell 请求头：version, command, clientID 长度, host 长度, host, port。
func WriteHeader(conn net.Conn, host string, port uint16, version int, reuse bool) error {
	if len(host) > 255 {
		return errors.New("snell 目标域名过长")
	}
	buf := make([]byte, 0, 4+len(host)+2)
	buf = append(buf, 1)
	if version == 2 || reuse {
		buf = append(buf, 5) // CommandConnectV2
	} else {
		buf = append(buf, 1) // CommandConnect
	}
	buf = append(buf, 0) // clientID 长度（第一版无 userKey）
	buf = append(buf, byte(len(host)))
	buf = append(buf, host...)
	buf = binary.BigEndian.AppendUint16(buf, port)
	_, err := conn.Write(buf)
	return err
}

const (
	commandTunnel = 0
	commandError  = 2
)

// replyConn 在首次读取时消费服务端回复字节（隧道建立或错误）。
// 与 mihomo 的 Snell.Read 一致：错误只在首次 Read 暴露，拨号阶段不阻塞。
type replyConn struct {
	net.Conn
	reply bool
}

func (c *replyConn) Read(b []byte) (int, error) {
	if !c.reply {
		if err := c.readReply(); err != nil {
			return 0, err
		}
	}
	return c.Conn.Read(b)
}

func (c *replyConn) readReply() error {
	var first [1]byte
	if _, err := io.ReadFull(c.Conn, first[:]); err != nil {
		return err
	}
	c.reply = true
	switch first[0] {
	case commandTunnel:
		return nil
	case commandError:
		var code [1]byte
		if _, err := io.ReadFull(c.Conn, code[:]); err != nil {
			return err
		}
		var l [1]byte
		if _, err := io.ReadFull(c.Conn, l[:]); err != nil {
			return err
		}
		msg := make([]byte, int(l[0]))
		if _, err := io.ReadFull(c.Conn, msg); err != nil {
			return err
		}
		return fmt.Errorf("snell 服务端错误 code=%d: %s", code[0], string(msg))
	default:
		return fmt.Errorf("snell 服务端返回未知命令 0x%02x", first[0])
	}
}

// StreamConn 在裸 TCP 上套协议记录层，返回的连接还需要先 WriteHeader。
func StreamConn(conn net.Conn, psk []byte, version int, mode V6Mode) (net.Conn, error) {
	switch {
	case version >= Version6:
		if err := ValidateV6PSK(psk); err != nil {
			return nil, err
		}
		return &replyConn{Conn: newV6Conn(conn, psk, mode)}, nil
	case version >= Version4:
		return &replyConn{Conn: newV4Conn(conn, psk)}, nil
	case version == Version1:
		c, err := newAEADConn(conn, NewChacha20Poly1305(psk))
		if err != nil {
			return nil, err
		}
		return &replyConn{Conn: c}, nil
	case version == Version2 || version == Version3:
		c, err := newAEADConn(conn, NewAES128GCM(psk))
		if err != nil {
			return nil, err
		}
		return &replyConn{Conn: c}, nil
	}
	return nil, fmt.Errorf("snell 版本 %d 不支持", version)
}

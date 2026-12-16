// vmess 客户端实现：移植自 mihomo（transport/vmess），
// 保留 AEAD 头、分块流与三种加密方式，去掉 XTLS/TLS 混合、HTTP/2 与多路复用等本项目不用的部分。
package outbound

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/fnv"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/FanchangWang/seno/internal/model"
	"github.com/FanchangWang/seno/internal/netx"
	"golang.org/x/crypto/chacha20poly1305"
)

const vmessVersion byte = 1

const (
	vmessSecurityAES128GCM        byte = 3
	vmessSecurityCHACHA20POLY1305 byte = 4
	vmessSecurityNone             byte = 5
)

type vmessOutbound struct {
	f        *connFactory
	uuid     [16]byte
	cmdKey   [16]byte
	security byte
	isAead   bool
}

func NewVMess(n *model.Node, dial *netx.Dialer) (Outbound, error) {
	uid, err := parseUUID(n.UUID)
	if err != nil {
		return nil, fmt.Errorf("vmess 节点 UUID 无效: %w", err)
	}
	if n.Transport != nil {
		switch strings.ToLower(n.Transport.Type) {
		case "", "tcp", "raw", "none", "ws", "websocket":
		default:
			return nil, fmt.Errorf("%w: vmess 传输层 %s", ErrUnsupportedFeature, n.Transport.Type)
		}
	}
	sec, err := vmessSecurity(n.Security)
	if err != nil {
		return nil, err
	}
	cmdKey := md5.Sum(append(uid[:], []byte("c48619fe-8f02-49e0-b9e9-edf763e17e21")...))
	return &vmessOutbound{
		f:        newConnFactory(n, dial),
		uuid:     uid,
		cmdKey:   cmdKey,
		security: sec,
		isAead:   n.AlterID == 0,
	}, nil
}

func vmessSecurity(s string) (byte, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
			return vmessSecurityAES128GCM, nil
		}
		return vmessSecurityCHACHA20POLY1305, nil
	case "aes-128-gcm":
		return vmessSecurityAES128GCM, nil
	case "chacha20-poly1305", "chacha20-ietf-poly1305":
		return vmessSecurityCHACHA20POLY1305, nil
	case "none", "zero":
		return vmessSecurityNone, nil
	default:
		return 0, fmt.Errorf("%w: vmess 加密方式 %s", ErrUnsupportedFeature, s)
	}
}

func (v *vmessOutbound) SupportsUDP() bool { return false }
func (v *vmessOutbound) Close() error      { return nil }

func (v *vmessOutbound) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := v.f.Dial(ctx, false)
	if err != nil {
		return nil, err
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		c.Close()
		return nil, err
	}
	port, err := parsePort(portStr)
	if err != nil {
		c.Close()
		return nil, err
	}
	ab := addrBytes(host)
	dst := &vmessDst{AddrType: ab[0], Addr: ab[1:], Port: uint(port)}
	vc, err := newVmessConn(c, v.uuid, v.cmdKey, dst, v.security, v.isAead)
	if err != nil {
		c.Close()
		return nil, err
	}
	return vc, nil
}

type vmessDst struct {
	AddrType byte
	Addr     []byte
	Port     uint
}

// ---- 连接 ----

type vmessConn struct {
	net.Conn
	reader      io.Reader
	writer      io.Writer
	dst         *vmessDst
	uuid        [16]byte
	cmdKey      [16]byte
	reqBodyIV   []byte
	reqBodyKey  []byte
	respBodyIV  []byte
	respBodyKey []byte
	respV       byte
	security    byte
	isAead      bool
	received    bool
}

func (vc *vmessConn) Write(b []byte) (int, error) { return vc.writer.Write(b) }

func (vc *vmessConn) Read(b []byte) (int, error) {
	if !vc.received {
		if err := vc.recvResponse(); err != nil {
			return 0, err
		}
		vc.received = true
	}
	return vc.reader.Read(b)
}

func newVmessConn(conn net.Conn, uuid, cmdKey [16]byte, dst *vmessDst, security byte, isAead bool) (*vmessConn, error) {
	randBytes := make([]byte, 33)
	if _, err := rand.Read(randBytes); err != nil {
		return nil, err
	}
	reqBodyIV := randBytes[:16]
	reqBodyKey := randBytes[16:32]
	respV := randBytes[32]

	var respBodyKey, respBodyIV []byte
	if isAead {
		k := sha256.Sum256(reqBodyKey)
		i := sha256.Sum256(reqBodyIV)
		respBodyKey, respBodyIV = k[:16], i[:16]
	} else {
		k := md5.Sum(reqBodyKey)
		i := md5.Sum(reqBodyIV)
		respBodyKey, respBodyIV = k[:], i[:]
	}

	var writer io.Writer
	var reader io.Reader
	switch security {
	case vmessSecurityNone:
		writer = &vmessChunkWriter{w: conn}
		reader = &vmessChunkReader{r: conn}
	case vmessSecurityAES128GCM:
		block, err := aes.NewCipher(reqBodyKey)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		writer = &vmessAEADWriter{w: conn, aead: aead, iv: reqBodyIV}
		block, err = aes.NewCipher(respBodyKey)
		if err != nil {
			return nil, err
		}
		aead, err = cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		reader = &vmessAEADReader{r: conn, aead: aead, iv: respBodyIV}
	case vmessSecurityCHACHA20POLY1305:
		key := make([]byte, 32)
		t := md5.Sum(reqBodyKey)
		copy(key, t[:])
		t = md5.Sum(key[:16])
		copy(key[16:], t[:])
		aead, err := chacha20poly1305.New(key)
		if err != nil {
			return nil, err
		}
		writer = &vmessAEADWriter{w: conn, aead: aead, iv: reqBodyIV}

		t = md5.Sum(respBodyKey)
		copy(key, t[:])
		t = md5.Sum(key[:16])
		copy(key[16:], t[:])
		aead, err = chacha20poly1305.New(key)
		if err != nil {
			return nil, err
		}
		reader = &vmessAEADReader{r: conn, aead: aead, iv: respBodyIV}
	default:
		return nil, fmt.Errorf("vmess 未知加密方式 %d", security)
	}

	vc := &vmessConn{
		Conn:        conn,
		dst:         dst,
		uuid:        uuid,
		cmdKey:      cmdKey,
		reqBodyIV:   reqBodyIV,
		reqBodyKey:  reqBodyKey,
		respV:       respV,
		respBodyIV:  respBodyIV,
		respBodyKey: respBodyKey,
		reader:      reader,
		writer:      writer,
		security:    security,
		isAead:      isAead,
	}
	if err := vc.sendRequest(); err != nil {
		return nil, err
	}
	return vc, nil
}

func (vc *vmessConn) sendRequest() error {
	timestamp := time.Now()
	buf := &bytes.Buffer{}
	buf.WriteByte(vmessVersion) // Ver
	buf.Write(vc.reqBodyIV)     // IV
	buf.Write(vc.reqBodyKey)    // Key
	buf.WriteByte(vc.respV)     // V
	buf.WriteByte(1)            // Opt: chunk stream

	p := randIntN(16)
	buf.WriteByte(byte(p<<4) | vc.security) // P | Sec
	buf.WriteByte(0)                        // Reserve
	buf.WriteByte(1)                        // Cmd: TCP
	binary.Write(buf, binary.BigEndian, uint16(vc.dst.Port))
	buf.WriteByte(vc.dst.AddrType)
	buf.Write(vc.dst.Addr)
	if p > 0 {
		padding := make([]byte, p)
		rand.Read(padding)
		buf.Write(padding)
	}
	f := fnv.New32a()
	f.Write(buf.Bytes())
	buf.Write(f.Sum(nil))

	if !vc.isAead {
		mbuf := &bytes.Buffer{}
		h := hmac.New(md5.New, vc.uuid[:])
		binary.Write(h, binary.BigEndian, uint64(timestamp.Unix()))
		mbuf.Write(h.Sum(nil))
		block, err := aes.NewCipher(vc.cmdKey[:])
		if err != nil {
			return err
		}
		stream := cipher.NewCFBEncrypter(block, hashTimestamp(timestamp))
		body := buf.Bytes()
		stream.XORKeyStream(body, body)
		mbuf.Write(body)
		_, err = vc.Conn.Write(mbuf.Bytes())
		return err
	}
	out := sealVMessAEADHeader(vc.cmdKey, buf.Bytes(), timestamp)
	_, err := vc.Conn.Write(out)
	return err
}

func (vc *vmessConn) recvResponse() error {
	var buf []byte
	if !vc.isAead {
		block, err := aes.NewCipher(vc.respBodyKey)
		if err != nil {
			return err
		}
		stream := cipher.NewCFBDecrypter(block, vc.respBodyIV)
		buf = make([]byte, 4)
		if _, err := io.ReadFull(vc.Conn, buf); err != nil {
			return err
		}
		stream.XORKeyStream(buf, buf)
	} else {
		lenKey := vmessKDF(vc.respBodyKey, "AEAD Resp Header Len Key")[:16]
		lenIV := vmessKDF(vc.respBodyIV, "AEAD Resp Header Len IV")[:12]
		block, _ := aes.NewCipher(lenKey)
		lenAEAD, _ := cipher.NewGCM(block)

		encLen := make([]byte, 18)
		if _, err := io.ReadFull(vc.Conn, encLen); err != nil {
			return err
		}
		plainLen, err := lenAEAD.Open(nil, lenIV, encLen, nil)
		if err != nil {
			return err
		}
		headerLen := binary.BigEndian.Uint16(plainLen)

		key := vmessKDF(vc.respBodyKey, "AEAD Resp Header Key")[:16]
		iv := vmessKDF(vc.respBodyIV, "AEAD Resp Header IV")[:12]
		block, _ = aes.NewCipher(key)
		aead, _ := cipher.NewGCM(block)
		enc := make([]byte, int(headerLen)+16)
		if _, err := io.ReadFull(vc.Conn, enc); err != nil {
			return err
		}
		buf, err = aead.Open(nil, iv, enc, nil)
		if err != nil {
			return err
		}
		if len(buf) < 4 {
			return errors.New("vmess 响应头长度异常")
		}
	}
	if buf[0] != vc.respV {
		return errors.New("vmess 响应头版本不匹配")
	}
	if buf[2] != 0 {
		return errors.New("vmess 不支持服务端下发动态端口")
	}
	return nil
}

func hashTimestamp(t time.Time) []byte {
	ts := make([]byte, 8)
	binary.BigEndian.PutUint64(ts, uint64(t.Unix()))
	h := md5.New()
	h.Write(ts)
	h.Write(ts)
	h.Write(ts)
	h.Write(ts)
	return h.Sum(nil)
}

func randIntN(n int) int {
	if n <= 0 {
		return 0
	}
	var b [1]byte
	rand.Read(b[:])
	return int(b[0]) % n
}

// ---- AEAD 头 ----

func vmessKDF(key []byte, path ...string) []byte {
	creator := &hmacCreator{value: []byte("VMess AEAD KDF")}
	for _, v := range path {
		creator = &hmacCreator{value: []byte(v), parent: creator}
	}
	h := creator.create()
	h.Write(key)
	return h.Sum(nil)
}

type hmacCreator struct {
	parent *hmacCreator
	value  []byte
}

func (h *hmacCreator) create() hash.Hash {
	if h.parent == nil {
		return hmac.New(sha256.New, h.value)
	}
	return hmac.New(h.parent.create, h.value)
}

func createAuthID(cmdKey []byte, unixTime int64) [16]byte {
	buf := &bytes.Buffer{}
	binary.Write(buf, binary.BigEndian, unixTime)
	rnd := make([]byte, 4)
	rand.Read(rnd)
	buf.Write(rnd)
	binary.Write(buf, binary.BigEndian, crc32.ChecksumIEEE(buf.Bytes()))
	block, _ := aes.NewCipher(vmessKDF(cmdKey, "AES Auth ID Encryption")[:16])
	var out [16]byte
	block.Encrypt(out[:], buf.Bytes())
	return out
}

func sealVMessAEADHeader(cmdKey [16]byte, data []byte, t time.Time) []byte {
	authID := createAuthID(cmdKey[:], t.Unix())
	nonce := make([]byte, 8)
	rand.Read(nonce)

	lenPlain := make([]byte, 2)
	binary.BigEndian.PutUint16(lenPlain, uint16(len(data)))

	lenKey := vmessKDF(cmdKey[:], "VMess Header AEAD Key_Length", string(authID[:]), string(nonce))[:16]
	lenIV := vmessKDF(cmdKey[:], "VMess Header AEAD Nonce_Length", string(authID[:]), string(nonce))[:12]
	block, _ := aes.NewCipher(lenKey)
	lenAEAD, _ := cipher.NewGCM(block)
	encLen := lenAEAD.Seal(nil, lenIV, lenPlain, authID[:])

	key := vmessKDF(cmdKey[:], "VMess Header AEAD Key", string(authID[:]), string(nonce))[:16]
	iv := vmessKDF(cmdKey[:], "VMess Header AEAD Nonce", string(authID[:]), string(nonce))[:12]
	block, _ = aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	encPayload := aead.Seal(nil, iv, data, authID[:])

	out := &bytes.Buffer{}
	out.Write(authID[:])
	out.Write(encLen)
	out.Write(nonce)
	out.Write(encPayload)
	return out.Bytes()
}

// ---- 分块流 ----

const (
	vmessLenSize   = 2
	vmessChunkSize = 1 << 14
	vmessMaxSize   = 17 * 1024
)

type vmessChunkReader struct {
	r       io.Reader
	buf     []byte
	sizeBuf []byte
	offset  int
}

func (cr *vmessChunkReader) Read(b []byte) (int, error) {
	if cr.sizeBuf == nil {
		cr.sizeBuf = make([]byte, vmessLenSize)
	}
	if cr.buf != nil {
		n := copy(b, cr.buf[cr.offset:])
		cr.offset += n
		if cr.offset == len(cr.buf) {
			cr.buf = nil
		}
		return n, nil
	}
	if _, err := io.ReadFull(cr.r, cr.sizeBuf); err != nil {
		return 0, err
	}
	size := int(binary.BigEndian.Uint16(cr.sizeBuf))
	if size > vmessMaxSize {
		return 0, errors.New("vmess 分块过大")
	}
	if len(b) >= size {
		if _, err := io.ReadFull(cr.r, b[:size]); err != nil {
			return 0, err
		}
		return size, nil
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(cr.r, buf); err != nil {
		return 0, err
	}
	n := copy(b, buf)
	cr.offset = n
	cr.buf = buf
	return n, nil
}

type vmessChunkWriter struct {
	w io.Writer
}

func (cw *vmessChunkWriter) Write(b []byte) (int, error) {
	n := 0
	for len(b) > 0 {
		chunk := len(b)
		if chunk > vmessChunkSize {
			chunk = vmessChunkSize
		}
		buf := make([]byte, vmessLenSize+chunk)
		binary.BigEndian.PutUint16(buf, uint16(chunk))
		copy(buf[vmessLenSize:], b[:chunk])
		if _, err := cw.w.Write(buf); err != nil {
			return n, err
		}
		n += chunk
		b = b[chunk:]
	}
	return n, nil
}

type vmessAEADWriter struct {
	w     io.Writer
	aead  cipher.AEAD
	nonce [32]byte
	count uint16
	iv    []byte
	lock  sync.Mutex
}

func (w *vmessAEADWriter) Write(b []byte) (int, error) {
	w.lock.Lock()
	defer w.lock.Unlock()
	n := 0
	for len(b) > 0 {
		chunk := vmessChunkSize - w.aead.Overhead()
		if len(b) < chunk {
			chunk = len(b)
		}
		payload := make([]byte, vmessLenSize+chunk+w.aead.Overhead())
		copy(payload[vmessLenSize:], b[:chunk])

		size := make([]byte, 2)
		binary.BigEndian.PutUint16(size, uint16(chunk+w.aead.Overhead()))
		binary.BigEndian.PutUint16(w.nonce[:2], w.count)
		copy(w.nonce[2:], w.iv[2:12])
		sealed := w.aead.Seal(nil, w.nonce[:w.aead.NonceSize()], b[:chunk], nil)
		w.count++

		copy(payload[:vmessLenSize], size)
		copy(payload[vmessLenSize:], sealed)
		if _, err := w.w.Write(payload[:vmessLenSize+chunk+w.aead.Overhead()]); err != nil {
			return n, err
		}
		n += chunk
		b = b[chunk:]
	}
	return n, nil
}

type vmessAEADReader struct {
	r       io.Reader
	aead    cipher.AEAD
	nonce   [32]byte
	buf     []byte
	offset  int
	iv      []byte
	sizeBuf []byte
	count   uint16
}

func (r *vmessAEADReader) Read(b []byte) (int, error) {
	if r.sizeBuf == nil {
		r.sizeBuf = make([]byte, vmessLenSize)
	}
	if r.buf != nil {
		n := copy(b, r.buf[r.offset:])
		r.offset += n
		if r.offset == len(r.buf) {
			r.buf = nil
		}
		return n, nil
	}
	if _, err := io.ReadFull(r.r, r.sizeBuf); err != nil {
		return 0, err
	}
	size := int(binary.BigEndian.Uint16(r.sizeBuf))
	if size > vmessMaxSize {
		return 0, errors.New("vmess 分块过大")
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(r.r, buf); err != nil {
		return 0, err
	}
	binary.BigEndian.PutUint16(r.nonce[:2], r.count)
	copy(r.nonce[2:], r.iv[2:12])
	plain, err := r.aead.Open(buf[:0], r.nonce[:r.aead.NonceSize()], buf[:size], nil)
	r.count++
	if err != nil {
		return 0, err
	}
	n := copy(b, plain)
	if len(b) >= len(plain) {
		return n, nil
	}
	r.offset = n
	r.buf = plain
	return n, nil
}

package netx

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 极简 WebSocket 客户端（只做 binary 透传，够代理与探测用）。
//
// 放在 netx 而不是 outbound：探活与出站共用同一份实现——
// 只做 WS 握手只能证明对端收下了这个 payload，证明不了它真能把数据转发出去，
// 需要自定义握手头时由调用方在它之上再包一层。

// 单帧上限，避免对端给一个超大长度时直接分配巨量内存。
const maxWSPayload = 16 << 20

type wsConn struct {
	net.Conn
	br      *bufio.Reader
	readBuf []byte
	wmu     sync.Mutex
}

// WSClient 在已建立的连接上完成 WS 握手，返回按流语义读写的 net.Conn。
// c 通常已经套过 TLS；host 用握手 Host 头，path 是完整路径（含 query）。
func WSClient(c net.Conn, host, path string) (net.Conn, error) {
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&b, "Host: %s\r\n", host)
	b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	fmt.Fprintf(&b, "Sec-WebSocket-Key: %s\r\n", base64.StdEncoding.EncodeToString(key))
	b.WriteString("Sec-WebSocket-Version: 13\r\n\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, err
	}
	c.SetReadDeadline(time.Time{})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("ws 握手失败: %s", resp.Status)
	}
	return &wsConn{Conn: c, br: br}, nil
}

func (w *wsConn) Read(p []byte) (int, error) {
	if len(w.readBuf) > 0 {
		n := copy(p, w.readBuf)
		w.readBuf = w.readBuf[n:]
		return n, nil
	}
	for {
		var head [2]byte
		if _, err := io.ReadFull(w.br, head[:]); err != nil {
			return 0, err
		}
		op := head[0] & 0x0f
		masked := head[1]&0x80 != 0
		size := int(head[1] & 0x7f)
		switch size {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return 0, err
			}
			size = int(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return 0, err
			}
			v := binary.BigEndian.Uint64(ext[:])
			if v > maxWSPayload {
				return 0, fmt.Errorf("ws 帧过大: %d", v)
			}
			size = int(v)
		}
		if size > maxWSPayload {
			return 0, fmt.Errorf("ws 帧过大: %d", size)
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return 0, err
			}
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(w.br, buf); err != nil {
			return 0, err
		}
		if masked {
			for i := range buf {
				buf[i] ^= mask[i%4]
			}
		}
		switch op {
		case 0x8: // close
			return 0, io.EOF
		case 0x9: // ping：回 pong，否则对端会在超时后断开
			w.wmu.Lock()
			err := w.writeFrame(0xA, buf)
			w.wmu.Unlock()
			if err != nil {
				return 0, err
			}
			continue
		case 0xa: // pong
			continue
		default:
			if size == 0 {
				continue
			}
			n := copy(p, buf)
			w.readBuf = buf[n:]
			return n, nil
		}
	}
}

// Write 把 p 切成 32KiB 的 binary 帧写出。读循环与 pong 回写可能并发，这里加锁。
func (w *wsConn) Write(p []byte) (int, error) {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	total := 0
	for len(p) > 0 {
		n := len(p)
		if n > 32*1024 {
			n = 32 * 1024
		}
		if err := w.writeFrame(0x2, p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (w *wsConn) writeFrame(op byte, p []byte) error {
	var head [8]byte
	head[0] = 0x80 | op // FIN | opcode
	var n int
	switch {
	case len(p) < 126:
		head[1] = 0x80 | byte(len(p))
		n = 2
	case len(p) < 65536:
		head[1] = 0x80 | 126
		binary.BigEndian.PutUint16(head[2:], uint16(len(p)))
		n = 4
	default:
		head[1] = 0x80 | 127
		binary.BigEndian.PutUint64(head[2:], uint64(len(p)))
		n = 10
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	frame := make([]byte, 0, n+4+len(p))
	frame = append(frame, head[:n]...)
	frame = append(frame, mask[:]...)
	start := len(frame)
	frame = append(frame, p...)
	for i := range frame[start:] {
		frame[start+i] ^= mask[i%4]
	}
	for len(frame) > 0 {
		nw, err := w.Conn.Write(frame)
		if err != nil {
			return err
		}
		if nw == 0 {
			return io.ErrUnexpectedEOF
		}
		frame = frame[nw:]
	}
	return nil
}

func (w *wsConn) Close() error { return w.Conn.Close() }

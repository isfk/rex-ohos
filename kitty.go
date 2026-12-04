package main

// kitty.go —— Kitty 图形协议编码。
//
// Rex 的终端核心（libghostty-vt）支持 Kitty graphics protocol，所以我们把
// 模拟器帧当作"图片"直接画在窗格上，而不是往屏幕上糊字符。
//
// 每帧走 ping-pong 双 id：先把新图叠上去，再删掉上一张，这样不会闪白。

import (
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"io"
	"time"
)

// kittyChunk 是单条 APC 序列里 base64 载荷的最大长度。
// Kitty 规范建议不超过 4096 字节。
const kittyChunk = 4096

// KittyWriter 负责往终端里推帧。
type KittyWriter struct {
	w      io.Writer
	idA    int
	idB    int
	useA   bool
	Format int    // 32 = RGBA（默认，Rex 下唯一可靠的格式），24 = RGB
	buf    []byte // 复用：压缩结果
	b64    []byte // 复用：base64 结果
	rgb    []byte // 复用：RGB 打包缓冲
	out    []byte // 复用：整帧的输出缓冲
	haveIx bool

	// 分段计时，给性能统计用
	LastEncode time.Duration
	LastWrite  time.Duration
	LastBytes  int // 上一次实际写出的字节数（含 APC 控制序列）
}

func NewKittyWriter(w io.Writer) *KittyWriter {
	return &KittyWriter{w: w, idA: 101, idB: 102, useA: true, Format: 32}
}

// pack 按目标格式准备像素数据。
func (k *KittyWriter) pack(img *Image) []byte {
	if k.Format == 32 {
		return img.Pix
	}
	need := img.W * img.H * 3
	if cap(k.rgb) < need {
		k.rgb = make([]byte, need)
	}
	k.rgb = k.rgb[:need]
	for i, j := 0, 0; i < len(img.Pix); i, j = i+4, j+3 {
		k.rgb[j] = img.Pix[i]
		k.rgb[j+1] = img.Pix[i+1]
		k.rgb[j+2] = img.Pix[i+2]
	}
	return k.rgb
}

// EnterAltScreen 切到备用屏、清屏、藏光标、把光标钉在左上角。
func (k *KittyWriter) EnterAltScreen() error {
	_, err := io.WriteString(k.w, "\x1b[?1049h\x1b[2J\x1b[H\x1b[?25l")
	return err
}

// LeaveAltScreen 清掉我们画过的图，恢复主屏与光标。
func (k *KittyWriter) LeaveAltScreen() error {
	_, err := io.WriteString(k.w,
		"\x1b_Ga=d,d=A,q=2\x1b\\"+
			"\x1b[?25h\x1b[?1049l")
	return err
}

// Draw 把图钉在 (arow, acol) 这个格子起的位置，占 cols × rows 个格子。
//
// 每帧都显式把光标移回锚点：终端里任何一行文本输出都会推动光标，
// 不重置的话图像会越画越靠下，而命中测试仍按原位换算——点击就偏了。
//
// 整帧只做一次 Write：早先每个 base64 分块都走一次 fmt.Fprintf，一帧就是
// 三十多次系统调用，实测这比压缩本身还慢。
func (k *KittyWriter) Draw(img *Image, acol, arow, cols, rows int) error {
	id := k.idA
	old := k.idB
	if !k.useA {
		id, old = k.idB, k.idA
	}
	k.useA = !k.useA

	enc0 := time.Now()
	payload := k.encode(img)

	k.out = k.out[:0]
	k.out = fmt.Appendf(k.out, "\x1b[%d;%dH", arow, acol)
	head := fmt.Appendf(nil, "a=T,f=%d,o=z,s=%d,v=%d,c=%d,r=%d,i=%d,q=2,C=1",
		k.Format, img.W, img.H, cols, rows, id)
	k.appendChunks(head, payload)

	// 新图已经画上去了，再撤掉旧图，避免闪烁
	if k.haveIx {
		k.out = fmt.Appendf(k.out, "\x1b_Ga=d,d=i,i=%d,q=2\x1b\\", old)
	}
	k.haveIx = true
	k.LastEncode = time.Since(enc0)

	wr0 := time.Now()
	_, err := k.w.Write(k.out)
	k.LastWrite = time.Since(wr0)
	k.LastBytes = len(k.out)
	return err
}

// encode 做 zlib 压缩 + base64 编码，返回 base64 结果（复用缓冲）。
func (k *KittyWriter) encode(img *Image) []byte {
	k.buf = k.buf[:0]
	zw, err := zlib.NewWriterLevel(&sliceWriter{&k.buf}, zlib.BestSpeed)
	if err != nil {
		return nil
	}
	if _, err := zw.Write(k.pack(img)); err != nil {
		return nil
	}
	if err := zw.Close(); err != nil {
		return nil
	}

	enc := base64.StdEncoding
	need := enc.EncodedLen(len(k.buf))
	if cap(k.b64) < need {
		k.b64 = make([]byte, need)
	}
	k.b64 = k.b64[:need]
	enc.Encode(k.b64, k.buf)
	return k.b64
}

// appendChunks 按 Kitty 规范把 base64 切成若干条 APC 序列追加到 out。
func (k *KittyWriter) appendChunks(head, payload []byte) {
	if len(payload) <= kittyChunk {
		k.out = append(k.out, "\x1b_G"...)
		k.out = append(k.out, head...)
		k.out = append(k.out, ';')
		k.out = append(k.out, payload...)
		k.out = append(k.out, "\x1b\\"...)
		return
	}
	first := true
	for len(payload) > 0 {
		n := min(kittyChunk, len(payload))
		chunk := payload[:n]
		payload = payload[n:]
		more := "1"
		if len(payload) == 0 {
			more = "0"
		}
		k.out = append(k.out, "\x1b_G"...)
		if first {
			k.out = append(k.out, head...)
			k.out = append(k.out, ',')
			first = false
		}
		k.out = append(k.out, 'm')
		k.out = append(k.out, '=')
		k.out = append(k.out, more...)
		k.out = append(k.out, ';')
		k.out = append(k.out, chunk...)
		k.out = append(k.out, "\x1b\\"...)
	}
}

// sliceWriter 让 zlib 直接写进我们的复用缓冲。
type sliceWriter struct{ b *[]byte }

func (s *sliceWriter) Write(p []byte) (int, error) {
	*s.b = append(*s.b, p...)
	return len(p), nil
}

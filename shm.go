//go:build darwin

package main

// shm.go —— 打开 HarmonyOS 模拟器导出的画面共享内存段。
//
// 模拟器以 -streamOutput 启动时，会在 POSIX 共享内存里建立一段名为
// /emu-shm-frame-<hdcPort> 的 ring，布局如下（小端）：
//
//	offset 0  u32  magic      'HMFR' (0x52464D48)
//	offset 4  u32  ready      帧就绪标记
//	offset 8  u32  seq        帧序号，用来判断有没有新帧
//	offset 12 u32  padding
//	offset 16 u64  timestamp  纳秒时间戳
//	offset 24 u32  width      画面宽（流分辨率，非真机分辨率）
//	offset 28 u32  height     画面高
//	offset 32 u32  reserved
//	offset 36 u32  reserved
//	offset 40 u32  payload    width*height*4
//	offset 44 ...  RGBA8888 像素，逐行从上到下
//
// payload 之后可能还有填充，所以整段长度不能直接当帧长用。

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

const (
	hmfrMagic  = 0x52464D48 // "HMFR"
	shmHeader  = 44
	shmNameFmt = "/emu-shm-frame-%d"
	// maxFrameBytes 限制单帧上限，防止损坏的帧头触发超大内存分配。
	maxFrameBytes = 64 << 20
)

// Header 是共享内存里的帧头。
type Header struct {
	Magic     uint32
	Ready     uint32
	Seq       uint32
	Timestamp uint64
	Width     uint32
	Height    uint32
	Payload   uint32
}

func parseHeader(b []byte) (Header, error) {
	if len(b) < shmHeader {
		return Header{}, errors.New("帧头不完整")
	}
	h := Header{
		Magic:     binary.LittleEndian.Uint32(b[0:]),
		Ready:     binary.LittleEndian.Uint32(b[4:]),
		Seq:       binary.LittleEndian.Uint32(b[8:]),
		Timestamp: binary.LittleEndian.Uint64(b[16:]),
		Width:     binary.LittleEndian.Uint32(b[24:]),
		Height:    binary.LittleEndian.Uint32(b[28:]),
		Payload:   binary.LittleEndian.Uint32(b[40:]),
	}
	if h.Magic != hmfrMagic {
		return h, fmt.Errorf("魔数不对：0x%08x，期望 0x%08x（HMFR）", h.Magic, hmfrMagic)
	}
	// 尺寸和 payload 必须自洽，否则后面按 payload 分配内存会被坏数据坑
	if h.Width == 0 || h.Height == 0 {
		return h, fmt.Errorf("帧尺寸非法：%dx%d", h.Width, h.Height)
	}
	want := uint64(h.Width) * uint64(h.Height) * 4
	if want > maxFrameBytes {
		return h, fmt.Errorf("帧太大：%dx%d（%d 字节）", h.Width, h.Height, want)
	}
	if uint64(h.Payload) != want {
		return h, fmt.Errorf("payload 与尺寸不符：%d ≠ %dx%dx4=%d", h.Payload, h.Width, h.Height, want)
	}
	return h, nil
}

// FrameSource 是模拟器画面在共享内存里的只读映射。
type FrameSource struct {
	Port int
	mm   []byte
}

// OpenFrameSource 打开端口 port 对应的共享内存段。
func OpenFrameSource(port int) (*FrameSource, error) {
	name := fmt.Sprintf(shmNameFmt, port)
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return nil, err
	}
	fd, _, errno := syscall.Syscall(
		syscall.SYS_SHM_OPEN,
		uintptr(unsafe.Pointer(p)),
		uintptr(syscall.O_RDONLY),
		0,
	)
	if errno != 0 {
		if errno == syscall.ENOENT {
			return nil, fmt.Errorf("找不到共享内存 %s：模拟器是不是没带 -streamOutput 启动？", name)
		}
		return nil, fmt.Errorf("shm_open(%s): %w", name, errno)
	}
	defer syscall.Close(int(fd))

	var st syscall.Stat_t
	if err := syscall.Fstat(int(fd), &st); err != nil {
		return nil, err
	}
	if st.Size < shmHeader {
		return nil, fmt.Errorf("共享内存段只有 %d 字节，太小了", st.Size)
	}
	mm, err := syscall.Mmap(int(fd), 0, int(st.Size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap: %w", err)
	}
	src := &FrameSource{Port: port, mm: mm}
	if _, err := src.Header(); err != nil {
		syscall.Munmap(mm)
		return nil, err
	}
	return src, nil
}

// Header 读取当前帧头。
func (f *FrameSource) Header() (Header, error) {
	return parseHeader(f.mm)
}

// Pixels 返回当前帧的 RGBA8888 数据（直接指向共享内存，调用方不要保留）。
//
// 注意：这块内存是模拟器正在写的缓冲区，直接拿来缩放会读到"半新半旧"的
// 帧——拖动画面时看到的那种抖动/撕裂就是这么来的。要稳定快照请用 Snapshot。
func (f *FrameSource) Pixels(h Header) ([]byte, error) {
	end := uint64(shmHeader) + uint64(h.Payload)
	if end > uint64(len(f.mm)) {
		return nil, fmt.Errorf("帧数据越界：需要 %d 字节，实际只有 %d", end, len(f.mm))
	}
	return f.mm[shmHeader:end:end], nil
}

// Snapshot 拷一份不会撕裂的帧数据到 dst。
//
// 共享内存没有双缓冲也没有锁，唯一的办法是：读序号 → memcpy → 再读序号，
// 前后一致就说明拷贝期间没有新帧落盘。1.78MB 的 memcpy 只要 0.2ms 左右，
// 而模拟器 60fps 是 16.7ms 一帧，撞上的概率很低，撞上就重试。
func (f *FrameSource) Snapshot(h Header, dst []byte) (Header, []byte, bool) {
	for try := 0; try < 4; try++ {
		before, err := f.Header()
		if err != nil {
			return h, nil, false
		}
		if int(before.Payload) > len(dst) {
			return before, nil, false
		}
		src, err := f.Pixels(before)
		if err != nil {
			return before, nil, false
		}
		n := copy(dst, src)
		after, err := f.Header()
		if err != nil {
			return before, nil, false
		}
		if after.Seq == before.Seq {
			return after, dst[:n], true
		}
		h = after
	}
	return h, nil, false
}

// Close 解除映射。
func (f *FrameSource) Close() error {
	return syscall.Munmap(f.mm)
}

// Size 返回映射长度，调试用。
func (f *FrameSource) Size() int { return len(f.mm) }

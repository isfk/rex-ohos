//go:build darwin

package main

// tty.go —— 终端相关：窗格像素尺寸、raw 模式。

import (
	"fmt"
	"syscall"
	"unsafe"
)

// WinSize 是 TIOCGWINSZ 的结果。注意 Rex 会填上 Xpixel/Ypixel，
// 这样我们就能知道窗格到底有多少设备像素可用。
type WinSize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

// GetWinSize 读取 fd 对应终端的行列数与像素尺寸。
func GetWinSize(fd int) (WinSize, error) {
	var ws WinSize
	if err := ioctl(fd, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); err != nil {
		return ws, fmt.Errorf("TIOCGWINSZ: %w", err)
	}
	return ws, nil
}

// rawMode 把终端切到 raw，返回还原函数。
type rawMode struct {
	fd    int
	saved syscall.Termios
}

func enterRawMode(fd int) (*rawMode, error) {
	var t syscall.Termios
	if err := ioctl(fd, syscall.TIOCGETA, unsafe.Pointer(&t)); err != nil {
		return nil, fmt.Errorf("TIOCGETA: %w", err)
	}
	saved := t

	// 关掉行缓冲、回显、信号、软件流控；保留 OPOST 让换行正常
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0

	if err := ioctl(fd, syscall.TIOCSETA, unsafe.Pointer(&t)); err != nil {
		return nil, fmt.Errorf("TIOCSETA: %w", err)
	}
	return &rawMode{fd: fd, saved: saved}, nil
}

func (r *rawMode) Restore() {
	if r == nil {
		return
	}
	_ = ioctl(r.fd, syscall.TIOCSETA, unsafe.Pointer(&r.saved))
}

package main

// shm_test.go —— 帧头校验。
//
// 共享内存里的数据来自另一个进程，不能假设它一定合法：宽高为 0、payload
// 和尺寸不符、尺寸大到离谱，都必须当场拒绝，否则后面按 payload 分配内存
// 会被坏数据坑成 OOM 或 panic。

import (
	"encoding/binary"
	"testing"
)

func makeHeader(width, height, payload uint32) []byte {
	b := make([]byte, shmHeader)
	binary.LittleEndian.PutUint32(b[0:], hmfrMagic)
	binary.LittleEndian.PutUint32(b[4:], 1) // ready
	binary.LittleEndian.PutUint32(b[8:], 7) // seq
	binary.LittleEndian.PutUint32(b[24:], width)
	binary.LittleEndian.PutUint32(b[28:], height)
	binary.LittleEndian.PutUint32(b[40:], payload)
	return b
}

func TestParseHeaderOK(t *testing.T) {
	h, err := parseHeader(makeHeader(900, 1978, 900*1978*4))
	if err != nil {
		t.Fatalf("合法帧头被拒：%v", err)
	}
	if h.Width != 900 || h.Height != 1978 {
		t.Fatalf("尺寸解析错误：%dx%d", h.Width, h.Height)
	}
}

func TestParseHeaderRejects(t *testing.T) {
	cases := []struct {
		name                string
		width, height, payl uint32
	}{
		{"零宽", 0, 100, 400},
		{"零高", 100, 0, 400},
		{"payload 不符", 100, 100, 999},
		// 8192×8192×4 = 256 MiB，超过 maxFrameBytes 但放得进 uint32
		{"尺寸过大", 8192, 8192, 8192 * 8192 * 4},
	}
	for _, c := range cases {
		if _, err := parseHeader(makeHeader(c.width, c.height, c.payl)); err == nil {
			t.Fatalf("%s 应被拒绝，但通过了", c.name)
		}
	}
}

func TestParseHeaderBadMagic(t *testing.T) {
	b := makeHeader(10, 10, 400)
	b[0] = 'X'
	if _, err := parseHeader(b); err == nil {
		t.Fatal("魔数错误应被拒绝")
	}
}

package main

// atomics.go —— 主循环里用的极简原子布尔。

import "sync/atomic"

type atomicBool struct{ v atomic.Bool }

func (b *atomicBool) Load() bool       { return b.v.Load() }
func (b *atomicBool) Store(x bool)     { b.v.Store(x) }
func (b *atomicBool) Swap(x bool) bool { return b.v.Swap(x) }

type atomicInt64 struct{ v atomic.Int64 }

func (a *atomicInt64) Load() int64   { return a.v.Load() }
func (a *atomicInt64) Store(x int64) { a.v.Store(x) }

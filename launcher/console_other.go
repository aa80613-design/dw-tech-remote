//go:build !windows

package main

// 개발·테스트용 (Windows 가 아닌 환경)
func setupConsole() {}

func running() bool { return false }

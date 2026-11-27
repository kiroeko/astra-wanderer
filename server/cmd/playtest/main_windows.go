//go:build windows && amd64

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	if err := run(); err != nil {
		message, _ := syscall.UTF16PtrFromString(err.Error())
		title, _ := syscall.UTF16PtrFromString("Astra Wanderer")
		messageBox := syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
		messageBox.Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x10)
		os.Exit(1)
	}
}

func run() (err error) {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	directory := filepath.Dir(executable)
	gamePath := filepath.Join(directory, "AstraWanderer.exe")
	serverPath := filepath.Join(directory, "AstraArenaServer.exe")
	for _, path := range []string{gamePath, serverPath, filepath.Join(directory, "astra_native.dll")} {
		if info, statErr := os.Stat(path); statErr != nil || info.IsDir() {
			return fmt.Errorf("试玩文件缺失：%s\n请解压完整的试玩包。", filepath.Base(path))
		}
	}

	server := exec.Command(serverPath, "-port", "0")
	server.Dir = directory
	server.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := server.StdoutPipe()
	if err != nil {
		return err
	}
	var diagnostics bytes.Buffer
	server.Stderr = &diagnostics
	if err := server.Start(); err != nil {
		return err
	}
	defer func() {
		_ = server.Process.Kill()
		_ = server.Wait()
		if err != nil && diagnostics.Len() > 0 {
			err = fmt.Errorf("%w\n%s", err, diagnostics.String())
		}
	}()

	ready := make(chan string, 1)
	go func() {
		reader := bufio.NewScanner(output)
		if reader.Scan() {
			fields := strings.Fields(reader.Text())
			if len(fields) >= 3 && fields[0] == "Listening" && fields[1] == "on" {
				ready <- fields[2]
				return
			}
		}
		ready <- ""
	}()
	var address netip.AddrPort
	select {
	case value := <-ready:
		address, err = netip.ParseAddrPort(value)
		if err != nil || !address.Addr().IsLoopback() || address.Port() == 0 {
			return errors.New("本机演武场未能启动。")
		}
	case <-time.After(8 * time.Second):
		return errors.New("本机演武场启动超时。")
	}

	var clients []*exec.Cmd
	for i, ticket := range []string{"local-player", "local-player-2"} {
		position := fmt.Sprintf("%d,%d", 50+i*470, 65+i*100)
		game := exec.Command(gamePath, "--resolution", "900x562", "--position", position,
			"--", "--address="+address.String(), "--ticket="+ticket, "--join")
		game.Dir = directory
		if err := game.Start(); err != nil {
			for _, client := range clients {
				_ = client.Process.Kill()
				_ = client.Wait()
			}
			return err
		}
		clients = append(clients, game)
	}

	for _, game := range clients {
		err = errors.Join(err, game.Wait())
	}
	return err
}

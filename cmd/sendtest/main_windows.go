// Command sendtest exercises Send with an explicitly authorized local folder.
// Optional model settings enable natural-language retrieval.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"filefindagent/internal/core"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func main() {
	root := flag.String("root", "", "仅授权此本地目录进行搜索和发送，必填绝对路径")
	data := flag.String("data", "", "联调数据父目录，按授权目录隔离保存")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	show := func(link string) {
		fmt.Printf("仅在本机打开此临时管理链接，请勿分享。按 Ctrl+C 停止。\n%s\n", link)
	}
	if err := run(ctx, *root, *data, show); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, root, dir string, show func(string)) error {
	if !filepath.IsAbs(root) || len(filepath.VolumeName(root)) != 2 {
		return errors.New("请用 -root 指定一个允许发送文件的本地目录，例如 -root D:\\资料")
	}
	root = filepath.Clean(root)
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return errors.New("找不到 -root 指定的目录")
	}
	base, err := send.DefaultDir()
	if err != nil {
		return err
	}
	if dir == "" {
		dir = filepath.Join(base, "demo")
	} else {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(dir, root); err == nil && filepath.IsLocal(rel) {
		return errors.New("联调数据目录禁止发送，请将 -root 设在 -data 之外")
	}
	// Keep the index and pending messages scoped to the same authorized root.
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))
	files, err := file.New(file.Config{
		Index: map[string]string{"demo": root}, Search: []string{root},
		Send: []string{root}, Deny: []string{dir, filepath.Dir(base)},
		CacheDir: filepath.Join(dir, "cache", scope),
	})
	if err != nil {
		return fmt.Errorf("初始化文件索引失败 %w", err)
	}
	defer files.Close()

	store := filepath.Join(dir, scope)
	models, err := loadModelSettings(store)
	if err != nil {
		return fmt.Errorf("读取模型设置失败 %w", err)
	}
	agent := core.New(files, models.Current)
	defer agent.Reset()
	svc, err := send.New(send.Config{Dir: store, Files: files, Run: agent.Run, ShouldMerge: agent.ShouldMerge})
	if err != nil {
		return fmt.Errorf("初始化 Send 失败 %w", err)
	}
	defer svc.Close(context.Background())
	if err := svc.Start(ctx); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p := newPanel(ctx, svc, listener.Addr().String(), root)
	p.models, p.resetCore = models, agent.Reset
	server := &http.Server{
		Handler: p, ReadTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	// The fragment stays in the browser. It is never sent in the HTTP request URI.
	show(fmt.Sprintf("http://%s/#%s", p.host, p.key))
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(timeout)
	}
}

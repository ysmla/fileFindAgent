package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"filefindagent/internal/adminindex"
	"filefindagent/internal/file"
)

type adminStatus struct {
	Drive   string `json:"drive"`
	Busy    bool   `json:"busy"`
	Message string `json:"message"`
	Failed  bool   `json:"failed"`
}

// Commands are serialized, but awaiting UAC and enumerating directories must
// not block ordinary search, revoking a grant, or shutting down the app.
func (a *App) startAdmin(drive string) error {
	return a.startSupplement(drive, adminindex.Exchange)
}

func (a *App) startSupplement(drive string, exchange func(context.Context, []byte) ([]byte, error)) error {
	eligible := false
	for _, v := range a.files.Status() {
		if v.Drive == drive && v.CanSupplement && (v.State == "partial" || v.State == "catching_up") {
			eligible = true
			break
		}
	}
	if !eligible {
		return file.ErrNoSupplement
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.admin.Busy {
		return errors.New("已有补充扫描正在进行")
	}
	ctx, cancel := context.WithTimeout(a.ctx, adminindex.Timeout)
	a.adminCancel = cancel
	a.adminSeq++
	seq := a.adminSeq
	a.admin = adminStatus{Drive: drive, Busy: true, Message: "正在请求 Windows 授权并补充索引…"}
	a.workers.Go(func() {
		defer cancel()
		n, err := a.files.Supplement(ctx, drive, exchange)
		result := adminStatus{Drive: drive, Failed: err != nil}
		switch {
		case errors.Is(err, adminindex.ErrCancelled), errors.Is(err, file.ErrNoSupplement):
			result.Message = err.Error()
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			result.Message = "补充扫描超时，普通索引保持可用。"
		case err != nil:
			result.Message = "无法补充索引，请使用同一 Windows 账户授权或稍后重试。普通索引保持可用。"
		case n == 0:
			result.Message = "扫描结束，没有新增可索引的文件。部分受保护目录仍可能受限。"
		default:
			result.Message = fmt.Sprintf("本次补充了 %d 条文件元数据，实际访问仍需普通账户具备读取权限。", n)
		}
		a.mu.Lock()
		if a.adminSeq != seq {
			a.mu.Unlock()
			return
		}
		a.admin = result
		a.adminCancel = nil
		a.mu.Unlock()
		a.record(drive + " " + result.Message)
	})
	return nil
}

func (a *App) invalidateAdmin(drive string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if drive != "" && !strings.EqualFold(a.admin.Drive, drive) {
		return
	}
	a.adminSeq++
	if a.adminCancel != nil {
		a.adminCancel()
		a.adminCancel = nil
	}
	a.admin = adminStatus{}
}

package app

import (
	"context"
	"crypto/rand"
	"slices"
	"strconv"
	"sync/atomic"

	"filefindagent/internal/file"
)

// A single shared disk index. The app replaces this view only after joining all
// Weixin workers. Rotating the prefix revokes old tickets even for the same login.
type remoteFiles struct {
	files  *file.Service
	view   atomic.Pointer[remoteScope] // canceled native reads can finish after Pause
	record func(string)
}
type remoteScope struct {
	roots  []string
	prefix string
}

func rootID(i int) string { return "r" + strconv.Itoa(i+1) }
func (s *remoteFiles) set(roots []root) {
	v := &remoteScope{prefix: "wx/" + rand.Text() + "/"}
	for i, r := range roots {
		if r.Send {
			v.roots = append(v.roots, rootID(i))
		}
	}
	s.view.Store(v)
}
func (s *remoteFiles) Search(ctx context.Context, q file.Query, scope file.Scope) (file.Result, error) {
	if scope.Session == "" {
		return file.Result{}, file.ErrDenied
	}
	v := s.view.Load()
	scope.Session = v.prefix + scope.Session
	ids := []string{}
	for _, id := range v.roots {
		if scope.RootIDs == nil || slices.Contains(scope.RootIDs, id) {
			ids = append(ids, id)
		}
	}
	scope.RootIDs = ids
	res, err := s.files.Search(ctx, q, scope)
	if err == nil && res.Complete && s.record != nil {
		label := "微信检索"
		if res.Skipped {
			label += "（可访问范围）"
		}
		s.record(label + " · 匹配 " + strconv.Itoa(res.Total) + " 个文件")
	}
	return res, err
}
func (s *remoteFiles) GetFileInfo(ctx context.Context, id string, r file.Ref) (file.Item, error) {
	return s.files.GetFileInfo(ctx, s.view.Load().prefix+id, r)
}
func (s *remoteFiles) PathForOwner(ctx context.Context, id string, r file.Ref) (string, error) {
	return s.files.PathForOwner(ctx, s.view.Load().prefix+id, r)
}
func (s *remoteFiles) OpenForSend(ctx context.Context, id string, r file.Ref) (*file.Attachment, error) {
	return s.files.OpenForSend(ctx, s.view.Load().prefix+id, r)
}

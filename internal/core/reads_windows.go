package core

import (
	"context"

	"filefindagent/internal/file"
)

// Native filesystem calls can outlive cancellation. Only read-only work can
// detach. Each operation owns and closes its handles, and cannot send anything.
var readSlots = make(chan struct{}, 2)

func readWithin[T any](ctx context.Context, read func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	select {
	case readSlots <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	type response struct {
		data T
		err  error
	}
	done := make(chan response, 1)
	go func() {
		defer func() { <-readSlots }()
		v, err := read()
		done <- response{v, err}
	}()
	select {
	case result := <-done:
		return result.data, result.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

type deadlineFiles struct{ Files }

func (f deadlineFiles) GetFileInfo(ctx context.Context, session string, ref file.Ref) (file.Item, error) {
	return readWithin(ctx, func() (file.Item, error) { return f.Files.GetFileInfo(ctx, session, ref) })
}
func (f deadlineFiles) PathForOwner(ctx context.Context, session string, ref file.Ref) (string, error) {
	return ResolvePath(ctx, f.Files, session, ref)
}

// ResolvePath bounds a user-initiated file action even if the underlying
// volume stops responding during the Windows identity check.
func ResolvePath(ctx context.Context, files Files, session string, ref file.Ref) (string, error) {
	return readWithin(ctx, func() (string, error) { return files.PathForOwner(ctx, session, ref) })
}

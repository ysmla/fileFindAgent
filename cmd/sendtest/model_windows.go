package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/localdata"
)

// Encrypt the endpoint, key and preview permission together. A copied key
// must not be paired with a different endpoint by editing an on-disk URL.
type modelSettings struct {
	path    string
	purpose []byte
	mu      sync.RWMutex
	cfg     model.Config
}

// This explicit allowlist is the only representation sent to the browser.
type modelStatus struct {
	BaseURL, Name        string
	HasKey, AllowPreview bool
}

func loadModelSettings(dir string) (*modelSettings, error) {
	s := &modelSettings{
		path:    filepath.Join(dir, "model.dat"),
		purpose: []byte("model/v1/" + filepath.Base(dir)),
	}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 128<<10))
	if err != nil || len(data) == 128<<10 || localdata.UnprotectJSON(s.purpose, data, &s.cfg) != nil || s.cfg.Validate() != nil {
		return nil, errors.New("模型设置损坏或无法解密，请检查当前 Windows 账户及 model.dat 文件")
	}
	return s, nil
}

func (s *modelSettings) Current() (model.Config, bool) {
	if s == nil {
		return model.Config{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg, s.cfg.Model != ""
}

func (s *modelSettings) status() modelStatus {
	cfg, _ := s.Current()
	return modelStatus{cfg.BaseURL, cfg.Model, cfg.APIKey != "", cfg.AllowPreview}
}

// Reset chat state before allowing Current to return a new endpoint.
func (s *modelSettings) save(cfg model.Config, reset func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persist(cfg); err != nil {
		return err
	}
	if reset != nil {
		reset()
	}
	s.cfg = cfg
	return nil
}

func (s *modelSettings) persist(cfg model.Config) error {
	if cfg.Model == "" {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := localdata.ProtectJSON(s.purpose, cfg)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".model-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.path)
}

func (p *panel) updateModel(w http.ResponseWriter, r *http.Request) {
	if p.models == nil {
		http.Error(w, "模型设置不可用。", http.StatusServiceUnavailable)
		return
	}
	// Serialize the read/retain/write sequence across tabs. An in-flight
	// settings edit must not restore a key after another tab has cleared it.
	if r.URL.Path != "/model/test" {
		p.actions.Lock()
		defer p.actions.Unlock()
	}
	var cfg model.Config
	if r.URL.Path == "/model/clear" {
		if r.PostForm.Get("confirm") != "yes" {
			http.Error(w, "请先确认清除模型设置。", http.StatusBadRequest)
			return
		}
	} else {
		cfg.BaseURL = strings.TrimSpace(r.PostForm.Get("baseURL"))
		cfg.Model = strings.TrimSpace(r.PostForm.Get("model"))
		cfg.APIKey = strings.TrimSpace(r.PostForm.Get("apiKey"))
		cfg.AllowPreview = r.PostForm.Get("allowPreview") == "yes"
		if old, ok := p.models.Current(); ok && cfg.BaseURL == old.BaseURL && cfg.APIKey == "" {
			cfg.APIKey = old.APIKey
		}
		if err := cfg.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if r.URL.Path == "/model/test" {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if err := model.Test(ctx, cfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	} else {
		if err := p.models.save(cfg, p.resetCore); err != nil {
			http.Error(w, "保存失败，请检查本机存储权限和剩余空间。", http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

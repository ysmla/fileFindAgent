package app

import (
	"errors"
	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/localdata"
	"filefindagent/internal/send"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type root struct {
	Path string `json:"path"`
	Send bool   `json:"send"`
}
type preferences struct {
	Theme         string `json:"theme"`
	AutoStart     bool   `json:"autoStart"`
	StartHidden   bool   `json:"startHidden"`
	Notifications bool   `json:"notifications"`
	MaxMiB        int64  `json:"maxMiB"`
}
type settings struct {
	Preferences       preferences
	Onboarded, Paused bool
	Model             model.Config
	Roots             []root
	Deny              []string
}

const purpose = "FileFindAgent/desktop/settings/v1"
const maxSettings = 1 << 20

func loadSettings(path string) (settings, error) {
	var c settings
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings{Preferences: preferences{Theme: "system", MaxMiB: 100}, Roots: []root{}, Deny: []string{}}, nil
	}
	if err != nil {
		return c, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	if err != nil || len(b) > maxSettings || localdata.UnprotectJSON([]byte(purpose), b, &c) != nil ||
		!c.Preferences.valid() || (c.Model.Model != "" && c.Model.Validate() != nil) {
		return settings{}, errors.New("无法读取客户端配置，请检查 Windows 账户及 settings.dat")
	}
	return c, nil
}
func (p preferences) valid() bool {
	return slices.Contains([]string{"system", "light", "dark"}, p.Theme) && p.MaxMiB >= 1 && p.MaxMiB <= send.MaxAllowedMiB
}

func (a *App) save(c settings) error {
	b, err := localdata.ProtectJSON([]byte(purpose), c)
	if err != nil || len(b) > maxSettings {
		return errors.New("无法加密设置或配置过大")
	}
	f, err := os.CreateTemp(a.dir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(a.dir, "settings.dat")); err != nil {
		return err
	}
	a.cfg.Store(&c)
	return nil
}

func (a *App) savePreferences(p preferences) error {
	if !p.valid() {
		return errors.New("请检查主题及单文件上限，单位为 MiB")
	}
	c := *a.cfg.Load()
	old := c.Preferences
	if p == old {
		return nil
	}
	d := a.desktop()
	if old.AutoStart != p.AutoStart {
		if d.AutoStart == nil || d.AutoStart(p.AutoStart) != nil {
			return errors.New("无法修改开机自启，请检查 Windows 权限")
		}
	}
	rollback := func() {
		if old.AutoStart != p.AutoStart {
			_ = d.AutoStart(old.AutoStart)
		}
	}
	if old.MaxMiB != p.MaxMiB {
		if err := a.wx.SetMaxMiB(p.MaxMiB); err != nil {
			rollback()
			return err
		}
	}
	c.Preferences = p
	if err := a.save(c); err != nil {
		rollback()
		if old.MaxMiB != p.MaxMiB {
			_ = a.wx.SetMaxMiB(old.MaxMiB)
		}
		return err
	}
	a.record("已更新应用设置")
	return nil
}

func (a *App) current() (model.Config, bool) {
	m := a.cfg.Load().Model
	return m, m.Model != ""
}

func (a *App) changePolicy(c settings) (err error) {
	old := *a.cfg.Load()
	reindex := !slices.Equal(c.Roots, old.Roots) || !slices.Equal(c.Deny, old.Deny)
	if !reindex && old.Model == c.Model {
		return nil
	}
	if reindex {
		if err = validateFolders(c, old, a.dataRoot); err != nil {
			return err
		}
	}
	a.cancelLogin()
	if err = a.wx.Pause(); err != nil {
		return err
	}
	defer func() {
		if !old.Paused && a.wx.Resume() != nil {
			err = errors.New("微信未恢复，请在概览中恢复服务")
		}
	}()
	if err = a.wx.DiscardPending(); err != nil {
		return errors.New("无法清除旧队列，设置未应用")
	}
	a.remote.Reset()
	a.resetChat()
	if reindex {
		a.invalidateAdmin("")
		if err = a.files.UpdateConfig(a.fileConfig(c)); err != nil {
			return errors.New("无法更新索引，请检查目录权限和范围")
		}
	}
	if err = a.save(c); err != nil {
		if reindex {
			_ = a.files.UpdateConfig(a.fileConfig(old))
		}
		return err
	}
	a.scope.set(c.Roots)
	if reindex {
		a.record("已更新文件授权范围")
	} else {
		a.record("已更新模型设置")
	}
	return nil
}

func inside(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && filepath.IsLocal(rel)
}
func validateFolders(c, old settings, dataRoot string) error {
	// Existing disconnected volumes can be kept or removed without mounting them.
	known := slices.Clone(old.Deny)
	for _, r := range old.Roots {
		known = append(known, r.Path)
	}
	check := func(p string) error {
		if len(filepath.VolumeName(p)) != 2 || !filepath.IsAbs(p) || strings.ContainsAny(p[2:], ":\x00") || filepath.Clean(p) != p || inside(p, dataRoot) {
			return errors.New("请使用本地磁盘目录，不能选择应用数据目录")
		}
		if !slices.Contains(known, p) {
			info, err := os.Lstat(p)
			if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("目录不存在或无法直接访问")
			}
		}
		return nil
	}
	for i, r := range c.Roots {
		if err := check(r.Path); err != nil {
			return err
		}
		for _, v := range c.Roots[:i] {
			if inside(v.Path, r.Path) || inside(r.Path, v.Path) {
				return errors.New("授权目录不能重复或相互包含")
			}
		}
	}
	for _, p := range c.Deny {
		if err := check(p); err != nil {
			return err
		}
		if !slices.ContainsFunc(c.Roots, func(r root) bool { return inside(p, r.Path) && !strings.EqualFold(p, r.Path) }) {
			return errors.New("排除项必须是授权目录下的子目录")
		}
	}
	return nil
}

func (a *App) fileConfig(c settings) file.Config {
	f := file.Config{Index: map[string]string{}, Deny: append(slices.Clone(c.Deny), a.dataRoot), CacheDir: a.dir}
	for i, r := range c.Roots {
		f.Index[rootID(i)] = r.Path
		f.Search = append(f.Search, r.Path)
		// Local preview and opening use File's checked handle. Only the restricted
		// remoteFiles adapter below is ever passed to Weixin.
		f.Send = append(f.Send, r.Path)
	}
	return f
}

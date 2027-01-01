package gateway

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const minAdminPassword = 12

// AdminPassword is shared by the console, the desktop launcher and the tray.
// Only a password managed in our own data directory has a writable path.
type AdminPassword struct {
	mu     sync.RWMutex
	value  string
	path   string
	source string
}

func OpenAdminPassword(dir string) (*AdminPassword, error) {
	p := &AdminPassword{}
	file, env := os.Getenv("GG_ADMIN_KEY_FILE"), os.Getenv("GG_ADMIN_KEY")
	switch {
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		p.value = strings.TrimSpace(string(raw))
		p.source = "file"
	case env != "":
		p.value = env
		p.source = "env"
	default:
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		p.path = filepath.Join(dir, "admin.key")
		raw, err := ensureFile(p.path, func() ([]byte, error) { return []byte(secret(32)), nil })
		if err != nil {
			return nil, err
		}
		p.value = strings.TrimSpace(string(raw))
		p.source = "local"
	}
	if utf8.RuneCountInString(p.value) < minAdminPassword {
		if p.path != "" {
			return nil, errors.New("管理密码文件无效")
		}
		return nil, errors.New("管理密码至少需要 12 位")
	}
	return p, nil
}

func (p *AdminPassword) Current() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.value
}

// SetInitialPassword is only used by the installer, before the server starts.
// An existing installation (including a reattached volume) must keep its key.
func SetInitialPassword(dir, value string) error {
	if os.Getenv("GG_ADMIN_KEY_FILE") != "" || os.Getenv("GG_ADMIN_KEY") != "" {
		return errors.New("管理密码已由外部配置指定")
	}
	if err := validatePassword(value); err != nil {
		return err
	}
	created := false
	_, err := ensureFile(filepath.Join(dir, "admin.key"), func() ([]byte, error) {
		created = true
		return []byte(value), nil
	})
	if err == nil && !created {
		return errors.New("已有管理密码，请保留原密码或登录控制台后修改")
	}
	return err
}

func validatePassword(value string) error {
	if n := utf8.RuneCountInString(value); !utf8.ValidString(value) || n < minAdminPassword || n > 256 {
		return errors.New("管理密码长度应为 12 到 256 位")
	}
	if strings.TrimSpace(value) != value || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return errors.New("管理密码首尾不能有空格，也不能包含控制字符")
	}
	return nil
}

// Keep the original Bearer API. Browsers cannot directly put UTF-8 passwords
// into fetch headers, so they can also use Basic with the fixed console user.
func adminCredential(r *http.Request) string {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return token
	}
	if user, pass, ok := r.BasicAuth(); ok && user == "gggateway" {
		return pass
	}
	return ""
}

func (p *AdminPassword) change(current, next string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.path == "" {
		return errors.New("管理密码由外部配置指定，无法在控制台修改")
	}
	if !equal(current, p.value) {
		return errors.New("管理密码已更改，请重新登录")
	}
	if err := validatePassword(next); err != nil {
		return err
	}
	if equal(next, p.value) {
		return errors.New("新密码与当前密码相同")
	}
	if err := replacePassword(p.path, next); err != nil {
		return errors.New("管理密码保存失败，请检查数据目录权限和剩余空间")
	}
	p.value = next
	return nil
}

// Write a private file in the same directory. The old password stays usable
// until the entire replacement has been flushed and renamed successfully.
func replacePassword(path, value string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".admin-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(value); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

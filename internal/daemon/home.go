package daemon

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/JoshuaMart/voight/internal/proxy"
)

// A Home is the folder where Voight keeps its projects, its token, and where it
// listens. It is private to the user.
type Home string

// DefaultHome is the folder named by VOIGHT_HOME, or .voight in that of the user.
func DefaultHome() (Home, error) {
	if dir := os.Getenv("VOIGHT_HOME"); dir != "" {
		dir, err := filepath.Abs(dir)
		return Home(dir), err
	}
	dir, err := os.UserHomeDir()
	return Home(filepath.Join(dir, ".voight")), err
}

func (h Home) path(name string) string { return filepath.Join(string(h), name) }

// create makes the folder, and closes it to others if it was open.
func (h Home) create() error {
	if err := os.MkdirAll(string(h), 0o700); err != nil {
		return err
	}
	return os.Chmod(string(h), 0o700)
}

// token returns the token of the owner, made the first time.
func (h Home) token() (string, error) {
	path := h.path("token")
	content, err := os.ReadFile(path)
	if token := strings.TrimSpace(string(content)); err == nil && token != "" {
		return token, os.Chmod(path, 0o600)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	token := rand.Text()
	return token, writeFile(path, []byte(token+"\n"))
}

// authority returns the certificate authority of the proxy, made the first time.
// The file has its private key.
func (h Home) authority() (*proxy.Authority, error) {
	path := h.path("authority.pem")
	content, err := os.ReadFile(path)
	if err == nil {
		a, err := proxy.ParseAuthority(content)
		if err != nil {
			// Another one is not made: the browsers trust the one that was there.
			return nil, fmt.Errorf("%s: %w: restore the file, or remove it to get a new authority", path, err)
		}
		return a, os.Chmod(path, 0o600)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	a, err := proxy.NewAuthority()
	if err != nil {
		return nil, err
	}
	if content, err = a.PEM(); err != nil {
		return nil, err
	}
	return a, writeFile(path, content)
}

// writeFile writes a private file at once: a reader sees the old one or the new.
func writeFile(path string, content []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(content)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// An instance tells the commands where the daemon is.
type instance struct {
	Address string `json:"address"`
	PID     int    `json:"pid"`
}

func (h Home) instance() (instance, error) {
	var i instance
	content, err := os.ReadFile(h.path("daemon.json"))
	if err != nil {
		return i, err
	}
	return i, json.Unmarshal(content, &i)
}

func (h Home) saveInstance(i instance) error {
	content, err := json.Marshal(i)
	if err != nil {
		return err
	}
	return writeFile(h.path("daemon.json"), content)
}

// lock takes the lock of the daemon. The system releases it when the process
// ends, however it does: a lock is never stale.
func (h Home) lock(how int) (*os.File, error) {
	file, err := os.OpenFile(h.path("daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), how|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// lockAlone takes the lock for the daemon. It insists a little: a command that
// looks for the daemon holds it for an instant.
func (h Home) lockAlone() (*os.File, error) {
	for attempt := 0; ; attempt++ {
		file, err := h.lock(syscall.LOCK_EX)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return file, err
		}
		if attempt == 20 {
			i, _ := h.instance()
			return nil, fmt.Errorf("Voight already runs in %s (process %d, listening on %s)", h, i.PID, i.Address)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ErrNotRunning means that no daemon uses the folder.
var ErrNotRunning = errors.New(`Voight is not running: start it with "voight serve"`)

// Find returns the address of the running daemon and the token of an agent, or
// that of the owner without a name.
//
// It trusts the lock and not the file with the address: after a crash, another
// program may listen there, and must not receive the token.
func (h Home) Find(agent string) (address, token string, err error) {
	if agent != "" {
		// Its absence matters more than that of the daemon.
		if token, err = h.agentToken(agent); err != nil {
			return "", "", err
		}
	}
	if _, err := os.Stat(string(h)); errors.Is(err, fs.ErrNotExist) {
		return "", "", ErrNotRunning
	}
	file, err := h.lock(syscall.LOCK_SH)
	if err == nil {
		file.Close()
		return "", "", ErrNotRunning
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return "", "", err
	}
	i, err := h.instance()
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", errors.New("Voight is starting: try again")
	}
	if err != nil {
		return "", "", err
	}
	if agent == "" {
		token, err = h.token()
	}
	return i.Address, token, err
}

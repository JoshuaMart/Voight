package daemon

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/api"
	"github.com/JoshuaMart/voight/internal/service"
)

// An Agent has a token of its own, in a file named after it. The daemon looks at
// the files for each call, so that an agent added or removed is at once.
type Agent struct {
	Name    string    `json:"name"`
	Actor   string    `json:"actor"` // as the history names it
	Created time.Time `json:"created"`
}

// The names are in lower case: two of them must not share a file on a system that
// ignores the case.
var agentName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func (h Home) agentPath(name string) (string, error) {
	if !agentName.MatchString(name) {
		return "", fmt.Errorf("%q cannot name an agent: use lower case letters, digits, dashes and underscores", name)
	}
	return filepath.Join(h.path("agents"), name), nil
}

// CreateAgent makes the token of a new agent.
func (h Home) CreateAgent(name string) error {
	path, err := h.agentPath(name)
	if err != nil {
		return err
	}
	if err := h.create(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("the agent %q already exists", name)
	}
	return writeFile(path, []byte(rand.Text()+"\n"))
}

// RemoveAgent forgets an agent: its token opens nothing from then on. What it did
// stays in the history.
func (h Home) RemoveAgent(name string) error {
	path, err := h.agentPath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		return noAgent(name)
	} else if err != nil {
		return err
	}
	return nil
}

func noAgent(name string) error {
	return fmt.Errorf("no agent is named %q: create it with \"voight agents create %s\"", name, name)
}

// Agents lists them, by name.
func (h Home) Agents() ([]Agent, error) {
	entries, err := os.ReadDir(h.path("agents"))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	all := []Agent{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !agentName.MatchString(entry.Name()) {
			continue // removed meanwhile, or not one of ours
		}
		all = append(all, Agent{Name: entry.Name(), Actor: service.AgentPrefix + entry.Name(), Created: info.ModTime()})
	}
	return all, err
}

func (h Home) agentToken(name string) (string, error) {
	path, err := h.agentPath(name)
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", noAgent(name)
	}
	token := strings.TrimSpace(string(content))
	if err == nil && token == "" {
		err = fmt.Errorf("the token of the agent %q is empty: remove it and create it again", name)
	}
	return token, err
}

// actors tells who holds a token.
func (h Home) actors(owner string) api.Actors {
	return func(given string) (string, bool) {
		if given == "" {
			return "", false
		}
		if sameToken(given, owner) {
			return service.Owner, true
		}
		agents, err := h.Agents()
		if err != nil {
			return "", false
		}
		for _, agent := range agents {
			if token, err := h.agentToken(agent.Name); err == nil && sameToken(given, token) {
				return agent.Actor, true
			}
		}
		return "", false
	}
}

func sameToken(a, b string) bool {
	first, second := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(first[:], second[:]) == 1
}

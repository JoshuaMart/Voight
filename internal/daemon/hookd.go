package daemon

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/JoshuaMart/voight/internal/hookd"
)

// HookdFile is where the address and the key of Hookd are, whether they are or not.
func (h Home) HookdFile() string { return h.path("hookd.json") }

// Hookd returns the address and the key of the Hookd server of the owner, empty when
// none is set. Like the tokens, no call of the API gives nor changes them. The daemon
// reads them each time, so that a change needs no restart.
func (h Home) Hookd() (hookd.Config, error) {
	var c hookd.Config
	content, err := os.ReadFile(h.HookdFile())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		err = json.Unmarshal(content, &c)
	}
	if err != nil {
		// The error of the parser may show a piece of the key.
		return hookd.Config{}, fmt.Errorf("the settings of Hookd cannot be read: set them again with \"voight hookd set\"")
	}
	return c, nil
}

// SetHookd changes them.
func (h Home) SetHookd(c hookd.Config) error {
	if _, err := hookd.New(c); err != nil {
		return err
	}
	content, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := h.create(); err != nil {
		return err
	}
	return writeFile(h.HookdFile(), append(content, '\n'))
}

// RemoveHookd forgets them.
func (h Home) RemoveHookd() error {
	err := os.Remove(h.HookdFile())
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no Hookd server is set")
	}
	return err
}

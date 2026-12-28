// Package service holds every operation of Voight. The API, and later the MCP
// tools, only decode a call, make it here, and encode the answer.
//
// It is the only place that records what is sent and checks the scope.
package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JoshuaMart/voight/internal/hookd"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/scope"
	"github.com/JoshuaMart/voight/internal/store"
)

// DefaultProject is the project opened when none was ever chosen.
const DefaultProject = "default"

// Options configures a [Service].
type Options struct {
	// Dir holds the projects. It is created if needed.
	Dir string
	// Own are the addresses that Voight listens on. Nothing is sent to them: a
	// target could reach the API through Voight otherwise.
	Own []netip.AddrPort
	// Proxy is where the live proxy listens, empty without one, and Authority signs
	// the certificates that it shows.
	Proxy     string
	Authority *proxy.Authority
	// Hookd gives the server of the callbacks, empty when none is set. It is asked each
	// time: the owner may change it meanwhile.
	Hookd func() (hookd.Config, error)
	// InClear tells which agents read the secrets, none when it is nil. It is asked for
	// each answer.
	InClear func(actor string) bool
}

// A Service runs the operations on the open project, one at a time.
type Service struct {
	options Options
	hookd   *connector

	// changing is held while the project changes, and mu while the pointer does.
	changing sync.Mutex
	mu       sync.RWMutex
	project  *project
	stopped  bool
}

// A project is an open project with what is running on it.
type project struct {
	name    string
	store   *store.Store
	ctx     context.Context // ends when the project closes
	cancel  context.CancelCauseFunc
	running sync.WaitGroup
	limiter scope.Limiter
	stopper scope.Stopper

	mu       sync.RWMutex
	settings Settings
	compiled *proxy.Ruleset // the rules of the settings
	lastRule int            // the number of the last one made

	traffic traffic
	breaks  breaks
	secrets secrets
	inClear func(actor string) bool
	surface surface

	hookd      *connector
	gatherer   gatherer
	identities sync.Mutex // held while they change
}

// New prepares a service. [Service.Open] opens its first project.
func New(options Options) (*Service, error) {
	s := &Service{options: options, hookd: &connector{config: options.Hookd}}
	// A process killed during the export of an agent leaves a copy in clear.
	left, err := filepath.Glob(filepath.Join(options.Dir, exportPrefix+"*"))
	for _, path := range left {
		err = errors.Join(err, os.Remove(path))
	}
	return s, errors.Join(err, os.MkdirAll(s.projectsDir(), 0o700))
}

// exportPrefix begins the name of the copy from which an export takes the secrets
// out.
const exportPrefix = ".export-"

func (s *Service) projectsDir() string { return filepath.Join(s.options.Dir, "projects") }

// use returns the open project, which stays open until release. The context
// returned ends with the project too.
//
// A call that [Follow] recorded keeps its project, which another one may have replaced
// since: its number means nothing elsewhere.
func (s *Service) use(ctx context.Context) (_ context.Context, p *project, release func(), err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	call, _ := ctx.Value(callKey{}).(journaled)
	switch {
	case call.project != nil:
		p = call.project // open until the end of the call
	case s.stopped:
		return nil, nil, nil, errStopping
	case s.project == nil:
		return nil, nil, nil, &Error{Kind: KindNotFound, Message: "no project is open"}
	default:
		p = s.project
	}
	p.running.Add(1)
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(p.ctx, func() { cancel(context.Cause(p.ctx)) })
	return ctx, p, func() {
		stop()
		cancel(nil)
		p.running.Done()
	}, nil
}

// enter is use for an operation whose answer goes to an actor. It takes the results of
// the operation, which defers done: what an agent may not see is then masked in them.
// TestOperationsEnter fails for an operation that gets the project another way.
func enter[Answer any](ctx context.Context, s *Service, actor string, answer *Answer, failure *error) (_ context.Context, v *reader, done func(), err error) {
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if v, err = p.readFor(ctx, actor); err != nil {
		release()
		return nil, nil, nil, err
	}
	return ctx, v, func() {
		defer release()
		show(v, answer, failure)
	}, nil
}

// close stops what is running on the project, waits until its results are
// recorded, and closes the file.
func (p *project) close(cause error) error {
	p.cancel(cause)
	p.running.Wait()
	return p.store.Close()
}

// Stop cancels what is running, records it, and closes the project. The calls in
// progress return, and the next ones fail.
func (s *Service) Stop() error {
	s.changing.Lock()
	defer s.changing.Unlock()
	s.mu.Lock()
	p := s.project
	s.project, s.stopped = nil, true
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.close(errStopping)
}

// A Project is a project file.
type Project struct {
	Name     string    `json:"name"`
	Open     bool      `json:"open"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	// Recovered is the number of sequences that a crash had interrupted, completed
	// when the project was opened. Only the answer to an opening has it.
	Recovered int `json:"recovered,omitzero"`
	// RecoveredBrowser is the same for the connections of the browser.
	RecoveredBrowser int `json:"recovered_browser,omitzero"`
	// Warnings are what went wrong around an opening that succeeded.
	Warnings []string `json:"warnings,omitempty"`
}

const extension = ".db"

var projectName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func (s *Service) projectPath(name string) (string, error) {
	if !projectName.MatchString(name) {
		return "", invalid("%q cannot name a project: use letters, digits, dots, dashes and underscores", name)
	}
	return filepath.Join(s.projectsDir(), name+extension), nil
}

// Projects lists the projects, by name.
func (s *Service) Projects() ([]Project, error) {
	files, err := filepath.Glob(filepath.Join(s.projectsDir(), "*"+extension))
	if err != nil {
		return nil, wrap(err, "")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	all := []Project{}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), extension)
		info, err := os.Stat(path)
		if err != nil || !projectName.MatchString(name) {
			continue // removed meanwhile, or not one of ours
		}
		all = append(all, describe(name, path, info, s.project))
	}
	slices.SortFunc(all, func(a, b Project) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

func describe(name, path string, info fs.FileInfo, current *project) Project {
	p := Project{
		Name: name, Path: path, Size: info.Size(), Modified: info.ModTime(),
		Open: current != nil && isFile(current.store.Path(), info),
	}
	// An open project keeps its last changes in a file beside.
	if recent, err := os.Stat(path + "-wal"); err == nil {
		p.Size += recent.Size()
		if recent.ModTime().After(p.Modified) {
			p.Modified = recent.ModTime()
		}
	}
	return p
}

// isFile compares files and not names, which may differ by case for one file.
func isFile(path string, info fs.FileInfo) bool {
	other, err := os.Stat(path)
	return err == nil && os.SameFile(other, info)
}

// LastProject is the name of the project opened last.
func (s *Service) LastProject() string {
	name, err := os.ReadFile(s.lastPath())
	if err != nil || !projectName.Match(name) {
		return DefaultProject
	}
	return string(name)
}

func (s *Service) lastPath() string { return filepath.Join(s.options.Dir, "project") }

// Creation says what [Service.Open] does with the file.
type Creation int

const (
	// MustExist fails when the project does not exist.
	MustExist Creation = iota
	// MustCreate fails when it does.
	MustCreate
	// MayCreate creates the project if needed.
	MayCreate
)

// Open opens a project and closes the one that was open, with its connections.
// When it fails, the open project stays open. It fails when results of that one
// wait for room on the disk, since closing it would lose them. Once the project
// has changed, what goes wrong is a warning.
func (s *Service) Open(name string, creation Creation) (*Project, error) {
	path, err := s.projectPath(name)
	if err != nil {
		return nil, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	info, err := os.Stat(path)
	switch exists := err == nil; {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, wrap(err, "")
	case exists && creation == MustCreate:
		return nil, invalid("the project %q already exists", name)
	case !exists && creation == MustExist:
		return nil, &Error{Kind: KindNotFound, Message: "no project is named \"" + name + "\""}
	}
	s.mu.RLock()
	current := s.project
	s.mu.RUnlock()
	if info != nil {
		if d := describe(name, path, info, current); d.Open {
			return &d, nil
		}
	}
	if current != nil {
		if err := current.store.WritePending(); err != nil {
			return nil, &Error{Kind: KindInternal, Message: fmt.Sprintf("the project %s stays open: %s", current.name, err)}
		}
	}
	p, err := s.openProject(name, path, creation != MustExist)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	previous, stopped := s.project, s.stopped
	if !stopped {
		s.project = p
	}
	s.mu.Unlock()
	if stopped {
		return nil, errors.Join(errStopping, p.close(errStopping))
	}
	d := Project{Name: name, Path: path, Open: true}
	if previous != nil {
		if err := previous.close(errProjectClosed); err != nil {
			d.Warnings = append(d.Warnings, fmt.Sprintf("the project %s was not closed well: %s", previous.name, err))
		}
	}
	if err := os.WriteFile(s.lastPath(), []byte(name), 0o600); err != nil {
		d.Warnings = append(d.Warnings, "the next start will not open this project by itself: "+err.Error())
	}
	if info, err := os.Stat(path); err != nil {
		d.Warnings = append(d.Warnings, err.Error())
	} else {
		warnings := d.Warnings
		d = describe(name, path, info, p)
		d.Warnings = warnings
	}
	recovered := p.store.Recovered()
	d.Recovered, d.RecoveredBrowser = recovered.Sequences, recovered.Browser
	return &d, nil
}

// Delete deletes a project that is not open, for good. It takes the exact name, on a
// disk that ignores case too. An agent may not: the history is the proof of what it
// did.
func (s *Service) Delete(actor, name string) (*Project, error) {
	if actor != Owner {
		return nil, invalid("only the owner deletes a project")
	}
	if _, err := s.projectPath(name); err != nil {
		return nil, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	all, err := s.Projects()
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(all, func(p Project) bool { return p.Name == name })
	switch {
	case at < 0:
		return nil, &Error{Kind: KindNotFound, Message: "no project is named \"" + name + "\""}
	case all[at].Open:
		return nil, invalid("the project %q is open: open or create another one first", name)
	}
	// The project goes last: after a failure it is still listed, to try again.
	for _, end := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Remove(all[at].Path + end); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, wrap(err, "")
		}
	}
	return &all[at], nil
}

func (s *Service) openProject(name, path string, create bool) (*project, error) {
	file, err := store.Open(path, create)
	if err != nil {
		return nil, wrap(err, "")
	}
	p := &project{name: name, store: file, inClear: s.options.InClear, hookd: s.hookd, gatherer: newGatherer()}
	p.ctx, p.cancel = context.WithCancelCause(context.Background())
	if err := p.loadSettings(); err != nil {
		return nil, errors.Join(wrap(err, ""), file.Close())
	}
	p.running.Add(1)
	go p.gather()
	return p, nil
}

// An Export is a copy of a project just written.
type Export struct {
	Path string `json:"path"`
	// Blank is true when stars take the place of the secrets.
	Blank bool `json:"blank,omitzero"`
}

// Export copies the open project to a new file, complete on its own. That of an
// agent has stars in place of the secrets: a file is one more way to read them.
func (s *Service) Export(ctx context.Context, actor, path string) (answer *Export, err error) {
	ctx, v, done, err := enter(ctx, s, actor, &answer, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	if !filepath.IsAbs(path) {
		return nil, invalid("%q is not an absolute path", path)
	}
	if v.secrets == nil {
		err = v.store.Export(ctx, path)
	} else {
		work := filepath.Join(s.options.Dir, exportPrefix+rand.Text())
		err = v.exportBlank(ctx, path, work)
	}
	if errors.Is(err, fs.ErrExist) {
		return nil, invalid("%s already exists", path)
	}
	if err != nil {
		return nil, v.failure(ctx, err)
	}
	return &Export{Path: path, Blank: v.secrets != nil}, nil
}

// Rebuild computes again what the history derives from the bytes, and returns
// how many exchanges changed.
func (s *Service) Rebuild(ctx context.Context) (int, error) {
	ctx, p, release, err := s.use(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	changed, err := p.store.Rebuild(ctx)
	p.surface.mu.Lock()
	p.surface.stale = true
	p.surface.mu.Unlock()
	return changed, wrap(err, "")
}

var errOwnAddress = errors.New("this is Voight itself, which sends nothing to its own address")

// Dial opens the connections of the engine and of the proxy. It ignores the proxy
// variables of the environment, which may name Voight.
func (s *Service) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	var own atomic.Bool // one of the addresses of the name is ours
	var mu sync.Mutex   // two addresses may be tried at once
	var tried []string
	dialer := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		mu.Lock()
		tried = append(tried, address)
		mu.Unlock()
		// The address is the one resolved, whatever name was asked for.
		to, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		for _, listener := range s.options.Own {
			if to.Port() == listener.Port() && isSame(to.Addr().Unmap(), listener.Addr().Unmap()) {
				own.Store(true)
				return errOwnAddress
			}
		}
		return nil
	}}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil && own.Load() {
		return nil, errOwnAddress // it matters more than the failure of the others
	}
	if err != nil {
		mu.Lock()
		defer mu.Unlock()
		return nil, alsoTried(err, tried)
	}
	return conn, nil
}

// alsoTried adds to the failure of a connection the addresses that it does not name: the
// dialer gives the error of one, and an agent takes the others for not tried.
func alsoTried(err error, tried []string) error {
	const most = 4
	var others []string
	failed, _ := errors.AsType[*net.OpError](err)
	for _, address := range tried {
		if (failed == nil || failed.Addr == nil || failed.Addr.String() != address) && !slices.Contains(others, address) {
			others = append(others, address)
		}
	}
	if len(others) == 0 {
		return err
	}
	more := ""
	if n := len(others) - most; n > 0 {
		others, more = others[:most], fmt.Sprintf(", %d more", n)
	}
	return fmt.Errorf("%w (also tried %s%s)", err, strings.Join(others, ", "), more)
}

// isSame reports whether a connection to an address reaches a listener on own.
func isSame(to, own netip.Addr) bool {
	if to == own || to.IsUnspecified() {
		return true
	}
	if !own.IsUnspecified() {
		return false
	}
	// It listens on every address of this machine.
	if to.IsLoopback() {
		return true
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return true // nothing says that this one is not ours
	}
	return slices.ContainsFunc(addresses, func(a net.Addr) bool {
		prefix, err := netip.ParsePrefix(a.String())
		return err == nil && prefix.Addr().Unmap() == to.WithZone("")
	})
}

package web_test

import (
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JoshuaMart/voight/internal/edit"
	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
)

// asked are the interfaces of what the interface sends. It reads the others.
var asked = map[string]reflect.Type{
	"SearchRequest": reflect.TypeFor[service.SearchRequest](), "HoldRequest": reflect.TypeFor[service.HoldRequest](),
	"Edit": reflect.TypeFor[edit.Edit](), "Rule": reflect.TypeFor[proxy.Rule](),
}

// answers are the calls whose answers types.ts describes. The other interfaces are
// reached from these.
var answers = map[string]reflect.Type{
	"SearchResult": reflect.TypeFor[service.SearchResult](), "Reading": reflect.TypeFor[service.Reading](), "OOB": reflect.TypeFor[service.OOB](),
	"Project": reflect.TypeFor[service.Project](), "Draft": reflect.TypeFor[service.Draft](), "Replay": reflect.TypeFor[service.Replay](),
	"Configuration": reflect.TypeFor[service.Configuration](), "ProxyStatus": reflect.TypeFor[service.ProxyStatus](), "Certificate": reflect.TypeFor[service.Certificate](),
	"Activity": reflect.TypeFor[service.Activity](), "HoldEvent": reflect.TypeFor[service.HoldEvent](), "Played": reflect.TypeFor[service.Played](), "Sitemap": reflect.TypeFor[service.Sitemap](),
}

// certain are the fields that may be absent in Go, and never are where the interface reads
// them.
var certain = map[string]string{"Reading.exchange": "only a sequence has none, and the interface knows which of them it asks for"}

// A member is a field of an interface, or of an object written in place.
type member struct {
	name     string
	optional bool
	kind     string
}

var (
	comment   = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	declared  = regexp.MustCompile(`(?s)export interface (\w+)(?: extends ([^{]+))? \{(.*?)\n\}`)
	extension = regexp.MustCompile(`^Omit<(\w+), (.*)>$`)
)

// members reads the fields of an object, each up to its semicolon.
func members(body string) (all []member) {
	depth, start := 0, 0
	add := func(text string) {
		if name, kind, found := strings.Cut(strings.TrimSpace(text), ":"); found {
			all = append(all, member{strings.TrimSuffix(name, "?"), strings.HasSuffix(name, "?"), strings.TrimSpace(kind)})
		}
	}
	for i, c := range body {
		switch c {
		case '{', '(', '<', '[':
			depth++
		case '}', ')', '>', ']':
			depth--
		case ';':
			if depth == 0 {
				add(body[start:i])
				start = i + 1
			}
		}
	}
	add(body[start:])
	return all
}

// This compares types.ts with the answers of the daemon: a field that is renamed or
// removed there is read as absent here, without any error.
func TestTypes(t *testing.T) {
	source, err := os.ReadFile("src/lib/types.ts")
	if err != nil {
		t.Fatal(err)
	}
	interfaces := map[string][]member{}
	for _, found := range declared.FindAllStringSubmatch(comment.ReplaceAllString(string(source), ""), -1) {
		all := members(found[3])
		if found[2] != "" {
			parent := extension.FindStringSubmatch(found[2])
			if parent == nil || interfaces[parent[1]] == nil {
				t.Fatalf("%s extends %s, which this test does not read", found[1], found[2])
			}
			for _, m := range interfaces[parent[1]] {
				if !strings.Contains(parent[2], "'"+m.name+"'") {
					all = append(all, m)
				}
			}
		}
		interfaces[found[1]] = all
	}

	seen := map[string]bool{}
	var compare func(at, kind string, of reflect.Type)
	object := func(at string, all []member, of reflect.Type) {
		fields := map[string]reflect.StructField{}
		for _, field := range reflect.VisibleFields(of) {
			if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" {
				fields[name] = field
			}
		}
		for _, m := range all {
			field, known := fields[m.name]
			if !known {
				t.Errorf("%s.%s is not in %s", at, m.name, of)
				continue
			}
			if absent := strings.Contains(field.Tag.Get("json"), ",omit"); absent && !m.optional && asked[at] == nil && certain[at+"."+m.name] == "" {
				t.Errorf("%s.%s may be absent: write %s?", at, m.name, m.name)
			}
			compare(at+"."+m.name, m.kind, field.Type)
		}
	}
	compare = func(at, kind string, of reflect.Type) {
		for of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		kind = strings.TrimSpace(strings.TrimSuffix(kind, " | null"))
		wrong := func() { t.Errorf("%s is a %s here, and %s in the daemon", at, kind, of) }
		if inside, is := strings.CutSuffix(kind, "[]"); is {
			if inside = strings.TrimSuffix(strings.TrimPrefix(inside, "("), ")"); of.Kind() != reflect.Slice {
				wrong()
				return
			}
			compare(at, inside, of.Elem())
			return
		}
		both := strings.Split(kind, " & ")
		switch {
		case len(both) > 1:
			for _, one := range both {
				compare(at, one, of)
			}
		case kind == "unknown":
		case strings.HasPrefix(kind, "{"):
			if of.Kind() != reflect.Struct {
				wrong()
				return
			}
			object(at, members(kind[1:len(kind)-1]), of)
		case interfaces[kind] != nil:
			if of.Kind() != reflect.Struct {
				wrong()
				return
			}
			// Once for each type: some hold themselves.
			if key := kind + " " + of.String(); !seen[key] {
				seen[key], seen[kind] = true, true
				object(kind, interfaces[kind], of)
			}
		case strings.HasPrefix(kind, "Record<string, "):
			if of.Kind() != reflect.Map {
				wrong()
				return
			}
			compare(at, strings.TrimSuffix(strings.TrimPrefix(kind, "Record<string, "), ">"), of.Elem())
		case kind == "Partial<Record<Condition, string>>":
			conditions := regexp.MustCompile(`type Condition = ([^;]+);`).FindStringSubmatch(string(source))[1]
			for _, name := range regexp.MustCompile(`'(\w+)'`).FindAllStringSubmatch(conditions, -1) {
				object(at, []member{{name[1], true, "string"}}, of)
			}
		case kind == "string", strings.HasPrefix(kind, "'"):
			if of.Kind() != reflect.String && of != reflect.TypeFor[time.Time]() && of != reflect.TypeFor[[]byte]() {
				wrong()
			}
		case kind == "number":
			if !slices.Contains([]reflect.Kind{reflect.Int, reflect.Int64, reflect.Float64, reflect.Uint32, reflect.Uint64}, of.Kind()) {
				wrong()
			}
		case kind == "boolean":
			if of.Kind() != reflect.Bool {
				wrong()
			}
		default:
			t.Errorf("%s: this test does not read %s", at, kind)
		}
	}
	for _, calls := range []map[string]reflect.Type{asked, answers} {
		for _, name := range slices.Sorted(maps.Keys(calls)) {
			compare(name, name, calls[name])
		}
	}
	for name := range interfaces {
		if !seen[name] {
			t.Errorf("no call above has %s", name)
		}
	}
	if len(interfaces) < 40 {
		t.Errorf("only %d interfaces were read", len(interfaces))
	}
}

// The interface sends as many accounts as the daemon takes, with anonymous.
func TestMostAccounts(t *testing.T) {
	number := func(path, form string) string {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(form).FindSubmatch(source)
		if found == nil {
			t.Fatalf("%s has no %s", path, form)
		}
		return string(found[1])
	}
	here, there := number("src/lib/repeater.svelte.ts", `const most = (\d+);`), number("../internal/service/replay.go", `const maxAccounts = (\d+)\n`)
	if a, b := atoi(t, here)+1, atoi(t, there); a != b {
		t.Errorf("%d accounts with anonymous, and the daemon takes %d", a, b)
	}
}

func atoi(t *testing.T, text string) int {
	t.Helper()
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

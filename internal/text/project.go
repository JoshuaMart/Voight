package text

import (
	"fmt"
	"strings"
	"time"

	"github.com/JoshuaMart/voight/internal/service"
)

// Projects writes one line per project.
func Projects(all []service.Project) string {
	w := newWriter()
	for _, p := range all {
		w.WriteString(Project(&p))
	}
	if len(all) == 0 {
		w.line("no project")
	}
	return w.String()
}

// Project writes the line of a project.
func Project(p *service.Project) string {
	parts := []string{p.Name}
	if p.Open {
		parts = append(parts, "open")
	}
	parts = append(parts, size(p.Size), p.Modified.Format(time.RFC3339), p.Path)
	line := strings.Join(parts, "  ") + "\n"
	if p.Recovered > 0 {
		line += fmt.Sprintf("sequences that a crash interrupted: %d, their exchanges say \"interrupted\"\n", p.Recovered)
	}
	if p.RecoveredBrowser > 0 {
		line += fmt.Sprintf("connections of the browser that a crash cut: %d\n", p.RecoveredBrowser)
	}
	for _, warning := range p.Warnings {
		line += "warning: " + warning + "\n"
	}
	return line
}

// Deleted tells which project is gone.
func Deleted(p *service.Project) string {
	return "deleted the project " + p.Name + ", " + size(p.Size) + ": " + p.Path + "\n"
}

// Export writes where a copy of the project is.
func Export(e *service.Export) string {
	if e.Blank {
		return "exported to " + e.Path + ", with stars in place of the secrets: a replay from it is not authenticated\n"
	}
	return "exported to " + e.Path + "\n"
}

// HAR writes what became of an export, and what the file lacks.
func HAR(e *service.HARExport) string {
	w := newWriter()
	secrets := "with their secrets in clear"
	if e.Masked {
		secrets = "with labels in place of the secrets"
	}
	w.line("%d exchanges exported to %s, %s", e.Exchanges, e.File, secrets)
	for _, l := range e.Lost {
		w.line("missing from %d of them: %s", l.Exchanges, l.What)
	}
	if len(e.Unwritten) > 0 {
		w.line("not there: the exchanges of %s, which cannot be written yet", strings.Join(e.Unwritten, ", "))
	}
	return w.String()
}

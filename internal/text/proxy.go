package text

import (
	"fmt"
	"slices"
	"strings"

	"github.com/JoshuaMart/voight/internal/proxy"
	"github.com/JoshuaMart/voight/internal/service"
)

// problems says what each kind of report means.
var problems = map[string]string{
	string(proxy.ReportHidden):      "never decrypted, as you asked",
	string(proxy.ReportUnreadable):  "went through unread",
	string(proxy.ReportUnreachable): "could not be reached",
	string(proxy.ReportRefused):     "the browser refused the connection",
	string(proxy.ReportRule):        "a rule failed",
}

// Left describes a request that a breakpoint let go.
func Left(l *service.Left) string {
	if l.Exchange == "" {
		return l.ID + " left, and is not recorded\n"
	}
	return l.ID + " left as " + l.Exchange + "\n"
}

// ProxyStatus writes what goes on in the live proxy.
func ProxyStatus(s *service.ProxyStatus) string {
	w := newWriter()
	if s.Address == "" {
		w.line("the live proxy does not run: start Voight without --proxy off")
	} else {
		w.line("the live proxy listens on %s, %d connections of the browser are open", s.Address, s.Connections)
	}
	if s.Held > 0 {
		w.line("%d of its requests wait at a breakpoint of the owner, in the web interface: their pages wait too", s.Held)
	}
	w.recording(&s.Recording)
	w.kept(s.KeptConnections)
	w.rules(s.Rules)
	if len(s.Ignored) > 0 {
		w.line("out of the scope, neither read nor recorded:")
	}
	for _, h := range s.Ignored {
		line := fmt.Sprintf("  %s  %d connections", inline(h.Host), h.Connections)
		if h.Excluded {
			line += "  excluded"
		}
		w.line("%s", line)
	}
	if i := slices.IndexFunc(s.Ignored, func(h service.IgnoredHost) bool { return !h.Excluded }); i >= 0 {
		w.line("to add one: configure --allow %s", Argument(strings.Join(append(slices.Clone(s.Allowed), s.Ignored[i].Host), ",")))
	}
	for _, p := range s.Problems {
		line := fmt.Sprintf("%s  %s  %d times", inline(p.Host), problems[p.Kind], p.Count)
		if p.Detail != "" {
			line += ", the last one: " + inline(p.Detail)
		}
		w.line("%s", line)
	}
	if s.NotShown > 0 {
		w.line("cut: %d more hosts or problems", s.NotShown)
	}
	return w.String()
}

// Certificate writes the certificate to install, and how.
func Certificate(c *service.Certificate) string {
	w := newWriter()
	w.WriteString(c.PEM)
	w.line("")
	w.line("name: %s", c.Name)
	w.line("SHA-256: %s", c.Fingerprint)
	w.line(`
Whoever has the private key of this authority reads the HTTPS of a browser that trusts it.
It stays in the folder of Voight. Use a browser profile made for tests, and Voight installs nothing by itself.

Save the certificate:  voight proxy certificate voight.pem

One run of Chrome, with its own profile and nothing to install (on macOS, chrome is
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"):
  chrome --user-data-dir=/tmp/voight-chrome --proxy-server=http://%[1]s \
    --proxy-bypass-list='<-loopback>' --ignore-certificate-errors-spki-list=%[2]s
Firefox, in a profile for tests: Settings, Certificates, View Certificates, Authorities, Import, trust it for websites.
  Then Settings, Network Settings, manual proxy %[1]s, also for HTTPS.
curl:  curl --cacert voight.pem --proxy http://%[1]s https://lab.test/
To remove it later, look for its name in the same list.`, proxyAddress(c.Proxy), c.KeyHash)
	return w.String()
}

func proxyAddress(address string) string {
	if address == "" {
		return "127.0.0.1:8080"
	}
	return address
}

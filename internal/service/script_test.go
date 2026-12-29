package service

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func mentionsOf(script string) string {
	var all []string
	for _, m := range readScript(script, false).found {
		text := strings.ReplaceAll(m.text, aValue, "+")
		if m.before {
			text = "+" + text
		}
		if m.after {
			text += "+"
		}
		all = append(all, strings.TrimSpace(m.method+" "+text))
	}
	return strings.Join(all, " | ")
}

// The addresses are those that a person would copy from the script, with the method of the
// call when it is written there.
func TestReadScript(t *testing.T) {
	for script, want := range map[string]string{
		`const cgi = "/cgi-bin/live/Data.py"`:                                                                        "/cgi-bin/live/Data.py",
		`document.forms[0].action = "ChangeLocale.do";`:                                                              "ChangeLocale.do",
		`h='<a href="EditMenu.do?action=del&name=' + id + '">Delete</a>'`:                                            "EditMenu.do?action=del&name=+",
		`u=cut(a,0,b.length-2)+'/svc/directoryService'`:                                                              "+/svc/directoryService",
		`A.post("/user/login",e),A.get("/user/logout"),A.delete("/event",{data:{id:e}})`:                             "POST /user/login | GET /user/logout | DELETE /event",
		`A.get("/date/".concat(e)),A.post("/page?n=".concat(e,"&size=").concat(a))`:                                  "GET /date/+ | POST /page?n=+&size=+",
		`x.open("PUT", "/files/1"); fetch("/a/b"); fetch("/a/c", {headers:{a:"b"},method:"POST"})`:                   "PUT /files/1 | GET /a/b | POST /a/c",
		`$.ajax({type:"POST",url:"save.php"}); $.ajax({url:"/list", method: 'PATCH'})`:                               "POST save.php | PATCH /list",
		"fetch(`${API}/users/${id}/orders?all=${x}`)":                                                                "GET +/users/${id}/orders?all=${x}",
		"load(`config/${n}.json`); m=`report-${n}`; g.get(\"\".concat(b,\"/x/y\"))":                                  "config/${n}.json | GET +/x/y",
		`{"url":"https:\/\/lab.test\/api\u0026x","next":"\/v2\/items"}`:                                              "https://lab.test/api&x | /v2/items",
		`"<a href=\"/quoted/one\">"`:                                                                                 "/quoted/one",
		`var r=/["']/g; go("/after/regexp")`:                                                                         "/after/regexp",
		`a("/same"); b.get("/same"); c("/same")`:                                                                     "GET /same",
		`fetch("../up/users"); require("../up/users"); require("./locale/fr.js")`:                                    "GET ../up/users",
		`t.match("/usr/share/gdal/x.csv","/dev/null","/tmp","/g","/","//","/*")`:                                     "",
		`["application/json","text/csv;charset=utf-8","image/svg+xml","DD/MM/YYYY","LAYERS/ADD"]`:                    "",
		`x="http://www.w3.org/2000/svg"; y="and/or"; z="menu.action"; w="a.b.c"; v="mailto:a@b.do"`:                  "",
		"t.test(h)?\"mock/short.json\":`service/link/shorten${n}?url=${encodeURIComponent(t)}`":                      "mock/short.json | service/link/shorten${n}?url=${encodeURIComponent(t)}",
		`x="api/v2/list?page=2"; y="is it a/b?no"; z="either/or?"; w="a/b?c:d"; v="n/m?x==y"`:                        "api/v2/list?page=2",
		`g.get(E+_+"find/item/"+e+"/"+t+"?kinds="+a).then(f)`:                                                        "GET +find/item/+/+?kinds=+",
		`g.get(E+"sum?from="+C+" "+v+"&to="+w.x(1,"(")+" "+F+"&at="+e)`:                                              "GET +sum?from=+&to=+&at=+",
		`u="".concat(E,"api/x/").concat(id,"/y?z=").concat(f(a,b)[0])`:                                               "+api/x/+/y?z=+",
		`h='<a href="/go.php?id='+id+'&x='+x+'">Go</a>'; i="/a/b"+(c?"d":"e")+'/f'; j="/a/c"+ -1`:                    "/go.php?id=+&x=+ | /a/b+/f | /a/c+",
		"k=`/m/${n}`+`/${o}/p`+\"/q/r\"; l=\"/s/t\"; l+=\"/u/v\"":                                                    "/m/${n}/+/p/q/r | /s/t | /u/v",
		"u=`tiles/${n}/x?id=${t.id}&${h.filter(e=>!e.split(\"=\").includes(\"no\")).join(\"&\")}`; v=\"/a/b\"":       "tiles/${n}/x?id=${t.id}&+ | /a/b",
		"get(`/a/${b({c:1})}/d`); x.get(z+`/e/${f(\"g\")}`+`/h`)":                                                    "/a/+/d | GET +/e/+/h",
		"x=`/a/${\"b`; y=\"/c/d\"; z=`/e/${f`":                                                                       "/a/${ | /c/d | /e/${f",
		`w=new Worker("js/one.worker.js");x=new SharedWorker('/two.js');importScripts("three.js")`:                   "GET js/one.worker.js | GET /two.js | GET three.js",
		`navigator.serviceWorker.register("sw.js");new Worker(new URL("./four.js",import.meta.url))`:                 "GET sw.js | GET ./four.js",
		`window.open("./data/log/" + month + year + ".htm", "_blank"); require("./data/" + name)`:                    "GET ./data/log/+.htm",
		`var u = "./data/" + d + ".csv"; import("./lang/" + l + ".js"); x = {"./a/fr.json":1}`:                       "./data/+.csv",
		`location.href="cart/show?id=1"; location = "/start"; window.location.assign("/end"); allocation = "/other"`: "GET cart/show?id=1 | GET /start | GET /end | /other",
		`new Worker("blob:x/y");new Worker(e);register("five.js");new Workers("six.js")`:                             "",
		`"unfinished /a/b`:   "",
		"`${a}${b}`+`${c}/`": "",
	} {
		if got := mentionsOf(script); got != want {
			t.Errorf("%s\ngot %s\nnot %s", script, got, want)
		}
	}
}

// What a script adds to a variable is told apart, with the variables that hold an address.
func TestReadScriptAdditions(t *testing.T) {
	for script, want := range map[string]string{
		`var PAGE = "/cgi/show?doc=1"; get (PAGE + "&c=list&d=" + d, "")`:          "PAGE &c=list&d=+ called | PAGE=/cgi/show?doc=1",
		`u = API + "?c=a"; p = p + "&mode=IR"; q("x" + f(1) + "&y=2")`:             "API ?c=a | p &mode=IR |  &y=2",
		`get(app.page + '&c=list')`:                                                " &c=list called",
		`a="/x/y"; a="/x/y"; b="/x/z"; b="/x/w"; c="/x/"+d; o.e="/x/v"`:            "a=/x/y b=",
		`"&nbsp;" + "&copy=" ; x("?q=1"); y(z + "a&b=1"); w(z + "& c=1")`:          "",
		`if (a == "/x/y") {} if (a != "/x/y") {} a >= "/x/y"; "/x/y" = 3; a: "/v"`: "",
	} {
		r := readScript(script, false)
		var all []string
		for _, a := range r.added {
			text := a.name + " " + strings.ReplaceAll(a.text, aValue, "+")
			if a.after {
				text += "+"
			}
			if a.called {
				text += " called"
			}
			all = append(all, text)
		}
		var bases []string
		for _, name := range slices.Sorted(maps.Keys(r.bases)) {
			bases = append(bases, name+"="+r.bases[name])
		}
		if len(bases) > 0 {
			all = append(all, strings.Join(bases, " "))
		}
		if got := strings.Join(all, " | "); got != want {
			t.Errorf("%s\ngot %s\nnot %s", script, got, want)
		}
	}
}

const appScript = `const API="/api/v1";export const get=(u)=>u;
A.get("/api/v1/users/".concat(id));A.post("/api/v1/users",e);A.delete("/api/v1/users/".concat(id));
fetch(API+"/orders");fetch(API+"/refunds");load("config/app.json");
icon="/img/logo.png";doc="https://docs.outside.test/help";old="/api/v1/users?sort=up";`

// The addresses of a script are compared with the history too. The start of some is not
// known: the end of a route is then enough.
func TestLinksOfAScript(t *testing.T) {
	s := newTest(t)
	configure(t, s, ConfigureRequest{Allowed: &[]string{"127.0.0.1"}})
	l := newLab(t, response("Content-Type: application/javascript\r\n", appScript))
	for _, path := range []string{"/app.js", "/api/v1/users/12", "/api/v1/users", "/api/v1/orders", "/static/config/app.json"} {
		mustSend(t, s, rawRequest(l.Target, "GET "+path+" HTTP/1.1\r\nHost: a\r\n\r\n"))
	}
	v := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	var got []string
	for _, a := range v.Code {
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s %s %q %v %v", a.Method, a.Address, a.Exchange, a.Methods, a.New)))
	}
	compareText(t, "the addresses", strings.Join(got, "\n"), `POST /api/v1/users "" [GET] []
DELETE /api/v1/users/... "" [GET] []
GET /api/v1/refunds "" [] []
/api/v1 "" [] []
/api/v1/users?sort=up "e3" [] [sort]
GET /api/v1/users/... "e2" [] []
GET /api/v1/orders "e4" [] []
config/app.json "e5" [] []`)
	if v.CodeCount != 8 || v.CodeNever != 4 || v.Count != 0 || len(v.Outside) != 1 || v.Outside[0].Host != "docs.outside.test" {
		t.Errorf("got %+v", v)
	}
}

// The scripts of a page are read too, its handlers included, and the pages of an answer go
// from its links to them.
func TestLinksAndScriptsOfAPage(t *testing.T) {
	s := newTest(t)
	server := newPages(t, `<a href="/one">1</a><a href="/two">2</a><script type="application/ld+json">{"a":"/not/this"}</script>
<script>go("/three")</script><script src="/four.js">"/not/that"</script><button onclick="location='/five?x='+y">5</button><!-- <script>"/not/there"</script> -->`)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"})
	var all []string
	for from := 0; ; {
		l := mustLinks(t, s, agent, ReadRequest{ID: "e1", From: from, Length: 1})
		for _, a := range slices.Concat(l.Shown, l.Code) {
			all = append(all, strings.TrimPrefix(a.Address, l.Origin))
		}
		if from = l.Next; from == 0 {
			break
		}
	}
	if got := strings.Join(all, " "); got != "/one /two /four.js /five?x=... /three" {
		t.Errorf("got %s", got)
	}
}

// The attributes of a page have no names of modules: a file there is an address, and an
// image is counted like that of a link, once.
func TestAddressesOfHandlers(t *testing.T) {
	s := newTest(t)
	server := newPages(t, `<img src="./data/one.gif"><a onclick="fill('./data/one.gif','One')">1</a> <a onclick="fill('./data/two.jpg','Two')">2</a>
<a onclick="fill('./data/jan.htm','January')">3</a> <a onclick="go('./module')">4</a><script>show("./data/three.htm", "/img/" + n + ".png")</script>`)
	mustSend(t, s, SendRequest{URL: server.URL + "/docs/index"})
	l := mustLinks(t, s, agent, ReadRequest{ID: "e1"})
	if len(l.Code) != 1 || l.Code[0].Address != "./data/jan.htm" || l.Assets != 3 {
		t.Errorf("got %+v, %d images", l.Code, l.Assets)
	}
}

// A script may be made to cost a lot too.
func TestReadHostileScript(t *testing.T) {
	var many strings.Builder
	for i := range 210_000 {
		fmt.Fprintf(&many, `a.get("/p%d");`, i)
	}
	for name, script := range map[string]string{
		"many": many.String(), "quotes": strings.Repeat(`"`, 5_000_000), "open": strings.Repeat(`"/aaa${`, 350_000),
		"slashes": strings.Repeat(`"\/`, 1_500_000), "concat": strings.Repeat(".concat(", 600_000) + `"/a/b"`, "sum": strings.Repeat(`"/a/b"+c+`, 200_000), "calls": strings.Repeat(`"/a/b"+f(((`, 25_000), "concats": `"/a/b"` + strings.Repeat(`.concat(a,"/x")`, 75_000),
		"leads": strings.Repeat(`a+`, 1_500_000) + `"/a/b"`, "spaces": `"/a/b"+` + strings.Repeat(" ", 4_000_000), "names": strings.Repeat(`"/a/b"+ `+strings.Repeat("n", 290)+`;`, 15_000),
		"templates": strings.Repeat("`/a${", 350_000), "expressions": strings.Repeat("`/a${\"", 350_000), "braces": strings.Repeat("`/a${"+strings.Repeat("{", 200), 15_000), "inserted": "`/a" + strings.Repeat("${a}", 1_000_000) + "`",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			left := readScript(script, false).left
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("it took %s", took)
			}
			if name == "many" && !left {
				t.Error("nothing is left")
			}
		})
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTunPanelUIBootstrapReadOnly(t *testing.T) {
	root := t.TempDir()
	original := []byte("<!doctype html><html><head><script>window.theme=true</script><script type=\"module\" src=\"assets/app.js\"></script></head><body></body></html>")
	if err := os.WriteFile(filepath.Join(root, "index.html"), original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	asset := []byte("window.dashboard=true;")
	if err := os.WriteFile(filepath.Join(root, "assets", "app.js"), asset, 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := tunPanelUIHandler(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/index.html"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			html := response.Body.String()
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(html, "<!doctype html>") {
				t.Fatal("UI entry must retain its document type and disable caching")
			}
			bootstrap := strings.Index(html, tunPanelSessionBootstrap)
			if bootstrap < 0 || bootstrap > strings.Index(html, "<script>window.theme") || bootstrap > strings.Index(html, "type=\"module\"") || strings.Count(html, tunPanelSessionBootstrap) != 1 {
				t.Fatal("session bootstrap must precede every dashboard script exactly once")
			}
			if !bytes.Equal([]byte(strings.Replace(html, tunPanelSessionBootstrap, "", 1)), original) {
				t.Fatal("UI content changed beyond the bootstrap")
			}
			head := httptest.NewRecorder()
			handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
			if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != response.Header().Get("Content-Length") {
				t.Fatal("HEAD must describe the same UI without a body")
			}
		})
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), asset) {
		t.Fatal("static assets must remain unchanged")
	}
	for _, path := range []string{"/", "/index.html", "/assets/app.js"} {
		for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodDelete} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader("replacement")))
			if response.Code != http.StatusMethodNotAllowed {
				t.Fatalf("static UI accepted %s", method)
			}
		}
	}
	unchanged, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil || !bytes.Equal(unchanged, original) {
		t.Fatal("bootstrap must not rewrite the installed public UI")
	}
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/missing.js", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatal("missing static asset must not receive the entry HTML")
	}
}

func TestTunPanelUIEscapesOldWorkerScope(t *testing.T) {
	if !strings.HasPrefix(tunPanelUIPath, "/") || !strings.HasSuffix(tunPanelUIPath, "/") || strings.HasPrefix(tunPanelUIPath, "/ui/") {
		t.Fatal("TUN UI entry must escape the old /ui/ service worker scope")
	}
	root := t.TempDir()
	files := map[string]string{
		"index.html":           `<!doctype html><html><head><script type="module" src="./assets/app.js"></script><link rel="manifest" href="./manifest.webmanifest"><script src="./registerSW.js"></script></head></html>`,
		"registerSW.js":        `navigator.serviceWorker.register('./sw.js', {scope:'./'});`,
		"sw.js":                `self.addEventListener('fetch',()=>{});`,
		"manifest.webmanifest": `{"name":"fixture","start_url":"./","scope":"./"}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "assets", "app.js"), []byte("fixture-module"), 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := tunPanelUIHandler(root)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(tunPanelUIPath, http.StripPrefix(tunPanelUIPath, handler))
	entry, err := url.Parse("http://127.0.0.1:19090" + tunPanelUIPath + "#/setup")
	if err != nil {
		t.Fatal(err)
	}
	for _, asset := range []string{"./", "./assets/app.js", "./registerSW.js", "./sw.js", "./manifest.webmanifest"} {
		t.Run(asset, func(t *testing.T) {
			relative, err := url.Parse(asset)
			if err != nil {
				t.Fatal(err)
			}
			target := entry.ResolveReference(relative)
			if !strings.HasPrefix(target.Path, tunPanelUIPath) || strings.HasPrefix(target.Path, "/ui/") {
				t.Fatal("relative UI asset returned to the old service worker scope")
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target.String(), nil))
			if asset == "./sw.js" {
				if response.Code != http.StatusGone || response.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("direct or dynamic service worker registration must be blocked")
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatal("relative UI asset unavailable under the migrated entry")
			}
			switch asset {
			case "./":
				if !strings.Contains(response.Body.String(), tunPanelSessionBootstrap) || !strings.Contains(response.Body.String(), `src="./assets/app.js"`) {
					t.Fatal("migrated entry lost the bootstrap or relative module path")
				}
			case "./assets/app.js":
				if response.Body.String() != "fixture-module" {
					t.Fatal("module asset changed")
				}
			case "./registerSW.js":
				if strings.Contains(response.Body.String(), "serviceWorker.register") || response.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/javascript") {
					t.Fatal("bundled worker loader must become an uncached no-op")
				}
			case "./manifest.webmanifest":
				if response.Body.String() != files["manifest.webmanifest"] {
					t.Fatal("manifest content changed")
				}
			}
		})
	}
	for _, name := range []string{"registerSW.js", "sw.js", "index.html"} {
		content, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(content) != files[name] {
			t.Fatal("installed public PWA assets must remain unchanged")
		}
	}
}

func TestTunPanelUIRequiresReadableIndex(t *testing.T) {
	if _, err := tunPanelUIHandler(t.TempDir()); err == nil {
		t.Fatal("missing UI index must fail before starting the panel listener")
	}
}

func TestTunPanelSessionBootstrapJavaScript(t *testing.T) {
	node := os.Getenv("MIHOMO_TEST_NODE")
	if node == "" {
		var err error
		node, err = exec.LookPath("node")
		if err != nil {
			t.Skip("Node.js is required to execute the bootstrap compatibility cases")
		}
	}
	bootstrap := strings.TrimSuffix(strings.TrimPrefix(tunPanelSessionBootstrap, `<script id="mihomolite-tun-session">`), "</script>")
	encoded, err := json.Marshal(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	program := `const assert=require('node:assert/strict');
const vm=require('node:vm');
const bootstrap=` + string(encoded) + `;
const origin='http://127.0.0.1:19090/tun-panel/';
const current=new URLSearchParams({hostname:'127.0.0.1',port:'19090',secret:'synthetic-current',disableUpgradeCore:'1',disableTunMode:'1'}).toString();
const cases=[
 ['current hash',origin+'#/setup?'+current,true],
 ['current search',origin+'?'+current+'#/setup',true],
 ['hash overrides stale search',origin+'?hostname=remote.invalid&port=1&secret=stale#/setup?'+current,true],
 ['new restricted secret',origin+'#/setup?'+current.replace('synthetic-current','synthetic-next'),true],
 ['different UI origin',origin.replace(':19090',':19091')+'#/setup?'+current,false],
 ['remote UI',origin.replace('127.0.0.1','remote.invalid')+'#/setup?'+current,false],
 ['HTTPS UI',origin.replace('http:','https:')+'#/setup?'+current,false],
 ['wrong backend host',origin+'#/setup?'+current.replace('hostname=127.0.0.1','hostname=remote.invalid'),false],
 ['wrong backend port',origin+'#/setup?'+current.replace('port=19090','port=9090'),false],
 ['empty secret',origin+'#/setup?'+current.replace('secret=synthetic-current','secret='),false],
 ['missing secret',origin+'#/setup?'+current.replace('secret=synthetic-current&',''),false],
 ['other driver',origin+'#/setup?'+current+'&type=dae',false],
 ['other path',origin+'#/setup?'+current+'&secondaryPath=/other',false],
 ['ordinary panel link',origin+'#/setup',false],
 ['different route',origin+'#/proxies?'+current,false],
 ['missing route',origin+'?'+current,false],
 ['missing core restriction',origin+'#/setup?'+current.replace('&disableUpgradeCore=1',''),false],
 ['missing TUN restriction',origin+'#/setup?'+current.replace('&disableTunMode=1',''),false],
 ['stale hash overrides current search',origin+'?'+current+'#/setup?port=9090',false]
];
for(const [name,href,clears] of cases){
 const saved=new Map([
  ['setup/active-uuid','synthetic-old-session'],
  ['setup/api-list',JSON.stringify([{uuid:'synthetic-old-session',password:'synthetic-old',type:'clash'},{uuid:'unrelated',type:'clash'}])],
  ['config/default-theme','dark'],['unrelated','keep']
 ]);
 const before=new Map(saved); const removed=[];
 const context={window:{location:{href}},URL,URLSearchParams,localStorage:{removeItem(key){removed.push(key);saved.delete(key)}}};
 vm.runInNewContext(bootstrap,context,{timeout:1000});
 assert.deepEqual(removed,clears?['setup/active-uuid']:[],name);
 for(const [key,value] of before)if(key!=='setup/active-uuid')assert.equal(saved.get(key),value,name);
}
vm.runInNewContext(bootstrap,{window:{location:{href:origin+'#/setup?'+current}},URL,URLSearchParams,localStorage:{removeItem(){throw Error('storage disabled')}}},{timeout:1000});
console.log('bootstrap JavaScript: '+cases.length+' URL/storage cases plus unavailable storage passed');
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node)
	command.Stdin = strings.NewReader(program)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("bootstrap JavaScript failed: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}

package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// An agent installed inside a WSL distro has its version read and is
// updated in the distro (@mewcoder on X: "可以支持wsl里的agent版本检测和更新吗"),
// the way the host's is: by the npm that owns it, run through wsl.exe in the
// distro. A distro that isn't running is never asked.
func TestWSLAgentCLIVersionAndUpdate(t *testing.T) {
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"version":"0.2.0"}`))
	}))
	oldRun := wslRunUpdate
	useRegistry(t, reg.URL)
	t.Cleanup(func() {
		reg.Close()
		wslRunUpdate = oldRun
		versions, latests, wslProbes = memo{}, memo{}, memo{}
	})
	versions, latests, wslProbes = memo{}, memo{}, memo{}

	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "home", "me", ".codex"), 0o755)
	const prefix = "/home/me/.nvm/versions/node/v22"
	const bin = prefix + "/bin/codex"
	const real = prefix + "/lib/node_modules/@openai/codex/bin/codex.js"
	fakeWSL(t, "Ubuntu\r\nStopped\r\n", "Ubuntu\r\n", map[string]string{
		"Ubuntu": "home:/home/me\ndir:.codex\nbin:codex " + bin + "\nroute:default via 172.20.0.1 dev eth0\n",
	}, map[string]string{"Ubuntu": root})

	var mu sync.Mutex
	version, asked := "0.1.0", map[string]int{}
	probe := wslRun
	wslRun = func(d time.Duration, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(args) > 4 && args[0] == "-d" && args[2] == "-e" {
			asked[args[1]]++
			switch args[3] {
			case "test":
				return nil, nil // writable, and npm is there
			case "sh":
				if args[4] == "-c" && strings.Contains(args[5], "readlink") {
					return []byte("bin:" + bin + "\nreal:" + real + "\ncode:0\nver:codex-cli " + version + " \n"), nil
				}
			}
		}
		return probe(d, args...)
	}
	var ran []string
	var during map[string]UpdateRun
	wslRunUpdate = func(_ time.Duration, u *updater) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append([]string{u.wsl, u.path}, u.cmd...)
		version = "0.2.0"
		// what it prints shows on the row while it runs, as in Windows
		fmt.Fprint(u.out, "added 1 package\r\n")
		during = UpdatesRunning()
		return nil, nil
	}

	ds := wslDistros()
	var d distro
	for _, x := range ds {
		if x.Name == "Ubuntu" {
			d = x
		}
	}
	a := wslAgent(wslKindOf("codex"), d)
	c, ok := a.CLI()
	if !ok || c.Version != "0.1.0" || c.Via != "npm" || c.Latest != "0.2.0" || !c.Update || c.Path != bin {
		t.Fatalf("CLI = %+v, %v", c, ok)
	}
	if !strings.Contains(c.Command, "npm install -g --prefix "+prefix) {
		t.Fatalf("command %q", c.Command)
	}
	if got, _ := CLIs(5 * time.Second); got[a.ID].Version != "0.1.0" {
		t.Fatalf("CLIs has no %s: %+v", a.ID, got)
	}

	c, err := a.UpdateCLI()
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "0.2.0" || c.Update {
		t.Fatalf("after the update: %+v", c)
	}
	want := []string{"Ubuntu", prefix + "/bin", prefix + "/bin/npm", "install", "-g", "--prefix", prefix, "@openai/codex@latest"}
	if strings.Join(ran, " ") != strings.Join(want, " ") {
		t.Fatalf("ran %q, want %q", ran, want)
	}
	if r := during[a.ID]; !strings.Contains(r.Command, "npm install -g --prefix "+prefix) || r.Line != "added 1 package" {
		t.Fatalf("while it ran: %+v", during)
	}
	if _, still := UpdatesRunning()[a.ID]; still {
		t.Fatal("still shown as running after it ended")
	}

	// a distro that isn't running is never asked
	stopped := wslAgent(wslKindOf("codex"), distro{Name: "Stopped", Home: "/home/s", Has: map[string]bool{"dir:.codex": true}})
	before := asked["Stopped"]
	if _, ok := stopped.CLI(); ok {
		t.Fatal("a stopped distro's CLI was read")
	}
	if _, err := stopped.UpdateCLI(); err == nil {
		t.Fatal("a stopped distro was updated")
	}
	if asked["Stopped"] != before {
		t.Fatalf("a stopped distro was asked %d times", asked["Stopped"]-before)
	}
}

// A pnpm global shim is a script, not a link. Only the package the
// agent actually uses may be updated, even in a custom PNPM_HOME (#10624).
func TestWSLPnpmShim(t *testing.T) {
	const home = "/home/me/my tools"
	const bin = home + "/claude"
	d := distro{Name: "Ubuntu"}
	w := wslCLI{bin: bin, real: bin, store: "/.pnpm/@anthropic-ai+claude-code@2/node_modules/@anthropic-ai/claude-code/", pnpm: home + "/pnpm"}
	u := wslHowInstalled(d, cliSpecs["claude"], w)
	if u == nil || u.via != "pnpm" || u.path != home || u.wsl != d.Name ||
		strings.Join(u.cmd, "|") != home+"/pnpm|add|-g|--allow-build=@anthropic-ai/claude-code|@anthropic-ai/claude-code@latest" {
		t.Fatalf("pnpm updater: %+v", u)
	}
	if u := wslHowInstalled(d, cliSpecs["codex"], w); u != nil {
		t.Errorf("Claude shim mistaken for Codex: %+v", u)
	}
	w.pnpm = ""
	if u := wslHowInstalled(d, cliSpecs["claude"], w); u != nil {
		t.Errorf("no pnpm in the distro: %+v", u)
	}
}

// Run both distro scripts under sh. The fake pnpm only prints its
// environment and arguments. Nothing on the host is installed or updated.
func TestWSLPnpmScripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the probe runs in a Linux distro")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "custom tools")
	if err := os.MkdirAll(filepath.Join(dir, "global"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := strings.ReplaceAll(pnpm10CodexShim, "$PNPM_HOME", dir)
	bin := file(t, filepath.Join(dir, "codex"), shim)
	file(t, filepath.Join(dir, "node"), "#!/bin/sh\necho codex-cli 0.179.0\n")
	file(t, filepath.Join(dir, "pnpm"), "#!/bin/sh\nprintf '%s\\n' \"$PNPM_HOME\" \"${PATH%%:*}\" \"$@\"\n")
	old := wslRun
	t.Cleanup(func() { wslRun = old })
	wslRun = func(_ time.Duration, args ...string) ([]byte, error) {
		if len(args) < 6 || args[3] != "sh" {
			return nil, fmt.Errorf("unexpected probe: %q", args)
		}
		cmd := exec.Command("/bin/sh", args[4:]...)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		return cmd.Output()
	}
	d := distro{Name: "TestWSLPnpmScripts", Paths: map[string]string{"codex": bin}}
	key := d.Name + "\x00codex"
	t.Cleanup(func() { wslProbes.forget(key) })
	probe := func() *updater {
		t.Helper()
		wslProbes.forget(key)
		w, ok := askWSLCLI(d, "codex", cliSpecs["codex"])
		if !ok || w.version() != "0.179.0" {
			t.Fatalf("probe: %+v", w)
		}
		return wslHowInstalled(d, cliSpecs["codex"], w)
	}
	u := probe()
	if u == nil || u.cmd[0] != filepath.Join(dir, "pnpm") {
		t.Fatalf("expected pnpm beside the shim: %+v", u)
	}
	out, err := wslRunUpdate(time.Minute, u)
	if err != nil || string(out) != dir+"\n"+dir+"\nadd\n-g\n@openai/codex@latest\n" {
		t.Fatalf("update: %q, %v", out, err)
	}
	if err := os.WriteFile(bin, []byte(shim+strings.Repeat("#", 64<<10)), 0o755); err != nil {
		t.Fatal(err)
	}
	if u := probe(); u != nil {
		t.Fatalf("oversized script: %+v", u)
	}
}

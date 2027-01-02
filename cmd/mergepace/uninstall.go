package main

// mergepace uninstall (#1798): takes away what the install line and
// `mergepace setup` put on this computer, after asking: every setup's
// access keys (cancelled first, then deleted, #1899), the service, the work
// folder and the program in ~/.local/bin. The agents' own files (their
// sign-in and settings) stay.

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// uninstallSys is what uninstall touches (made from this computer by
// realUninstallSys, from test folders in tests).
type uninstallSys struct {
	goos, home string
	// keys is the keys folder (keyDir), every setup in it; work the work
	// folder (the cache folder's mergepace).
	keys, work string
	setups     []setupEntry
	in         io.Reader
	out        io.Writer
	// interactive: a person can answer; yes: --yes was given.
	interactive, yes bool
	// cancel cancels one access key on its server (cancelKey).
	cancel func(workerKey) error
	// run runs a command that stops the service, with uid for launchd.
	run func(argv ...string) (string, error)
	uid string
}

func runUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "don't ask first (for scripts)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // --help printed the help
		}
		return err
	}
	sys, err := realUninstallSys()
	if err != nil {
		return err
	}
	sys.yes = *yes
	return uninstall(sys)
}

// realUninstallSys is uninstallSys for this computer.
func realUninstallSys() (uninstallSys, error) {
	svc, err := realServiceSys()
	if err != nil {
		return uninstallSys{}, err
	}
	keys, err := keyDir()
	if err != nil {
		return uninstallSys{}, fmt.Errorf("finding Mergepace's folder: %w", err)
	}
	work := ""
	if c, err := os.UserCacheDir(); err == nil {
		work = filepath.Join(c, "mergepace")
	}
	return uninstallSys{goos: runtime.GOOS, home: svc.home, keys: keys, work: work, setups: listSetups(),
		in: os.Stdin, out: os.Stdout, interactive: workInteractive(), cancel: cancelKey, run: svc.run, uid: svc.uid}, nil
}

// uninstallItem is one thing uninstall takes away.
type uninstallItem struct {
	what string // as people read it
	path string // removed with everything in it
}

// programPath is where the install line puts the program.
func (u uninstallSys) programPath() string {
	return filepath.Join(u.home, ".local", "bin", "mergepace")
}

// servicePaths are the service's file and, on macOS, its log.
func (u uninstallSys) servicePaths() (file, log string) {
	if u.goos == "darwin" {
		return filepath.Join(u.home, "Library", "LaunchAgents", serviceLabel+".plist"), filepath.Join(u.home, "Library", "Logs", "mergepace-worker.log")
	}
	return filepath.Join(u.home, ".config", "systemd", "user", serviceUnit), ""
}

// shown is path as people read it: from the home folder as ~/...
func (u uninstallSys) shown(path string) string {
	if rel, err := filepath.Rel(u.home, path); err == nil && u.home != "" && !strings.HasPrefix(rel, "..") {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
}

// exists reports whether path is there.
func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// uninstallItems lists what is there to take away, in the order it goes.
func (u uninstallSys) uninstallItems() (items []uninstallItem, service bool) {
	for _, s := range u.setups {
		items = append(items, uninstallItem{what: fmt.Sprintf("the setup %s (%s): its access keys are cancelled", s.name, describeSetup(s.setupFacts))})
	}
	if exists(u.keys) {
		items = append(items, uninstallItem{what: "its settings, " + u.shown(u.keys), path: u.keys})
	}
	file, log := u.servicePaths()
	if exists(file) {
		service = true
		items = append(items, uninstallItem{what: "the service that starts it with the computer, " + u.shown(file), path: file})
	}
	if exists(log) {
		items = append(items, uninstallItem{what: "the service's messages, " + u.shown(log), path: log})
	}
	if exists(u.work) {
		items = append(items, uninstallItem{what: "the folder its agents worked in, " + u.shown(u.work), path: u.work})
	}
	if p := u.programPath(); exists(p) {
		items = append(items, uninstallItem{what: "the program, " + u.shown(p), path: p})
	}
	return items, service
}

// uninstall asks, then takes everything away. Nothing is removed until
// every access key is cancelled: a key left on the server would still work.
func uninstall(u uninstallSys) error {
	items, service := u.uninstallItems()
	if len(items) == 0 {
		fmt.Fprintln(u.out, "Nothing of Mergepace's is on this computer, so there's nothing to remove.")
		return nil
	}
	fmt.Fprintln(u.out, "This removes from this computer:")
	for _, it := range items {
		fmt.Fprintf(u.out, "  - %s\n", it.what)
	}
	fmt.Fprintln(u.out, "The agents' own files (their sign-in and settings) stay.")
	if !u.yes {
		if !u.interactive {
			return errors.New("mergepace uninstall asks before it removes anything: run it in a terminal, or add --yes")
		}
		fmt.Fprint(u.out, "Remove them? [y/N] ")
		line, _ := bufio.NewReader(u.in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(u.out, "Nothing was removed.")
			return nil
		}
	}
	if err := u.cancelKeys(); err != nil {
		return err
	}
	if service {
		u.stopService()
	}
	var failed []string
	for _, it := range items {
		if it.path == "" {
			continue
		}
		if err := os.RemoveAll(it.path); err != nil {
			failed = append(failed, u.shown(it.path))
		}
	}
	if service && u.goos != "darwin" {
		_, _ = u.run("systemctl", "--user", "daemon-reload") // forgets the unit whose file is gone
	}
	if len(failed) > 0 {
		return fmt.Errorf("the access keys are cancelled, but these couldn't be removed: %s. Remove them yourself", andList(failed))
	}
	fmt.Fprintln(u.out, "Removed Mergepace from this computer. A worker still running in another window stops, as its keys no longer work. To add an agent here again, make a new line on Mergepace's Agents page.")
	return nil
}

// cancelKeys cancels every setup's access keys on their servers.
func (u uninstallSys) cancelKeys() error {
	for _, s := range u.setups {
		for _, r := range workerRoles {
			k, _, err := readKeyAt(filepath.Join(s.dir, "worker-"+r+".json"))
			if err != nil {
				continue // no key for that role, or one that can't be read: nothing to cancel
			}
			if err := u.cancel(k); err != nil {
				return fmt.Errorf("couldn't cancel the %s access key of %s (%v), so nothing was removed and it still works. Run mergepace uninstall again in a minute", r, s.name, err)
			}
		}
	}
	return nil
}

// stopService stops the service and forgets it, before its file goes. A
// stop that fails is said, and the rest goes on: with its file and the
// program gone it can't start again.
func (u uninstallSys) stopService() {
	var argvs [][]string
	if u.goos == "darwin" {
		argvs = [][]string{{"launchctl", "bootout", "gui/" + u.uid + "/" + serviceLabel}}
	} else {
		argvs = [][]string{{"systemctl", "--user", "disable", "--now", serviceUnit}}
	}
	for _, argv := range argvs {
		if _, err := u.run(argv...); err != nil {
			fmt.Fprintf(u.out, "The service didn't stop by itself (%v); it can't start again once its file is gone.\n", err)
		}
	}
}

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"movielist-app/internal/storage"
)

type pagesTestExit int

func (e pagesTestExit) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e pagesTestExit) ExitCode() int { return int(e) }

func pagesTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runPagesGit(t.Context(), dir, "git", args...)
	if err != nil {
		t.Fatalf("fixture git %s: %s: %v", args[0], out, err)
	}
	return strings.TrimSpace(string(out))
}

func pagesTestWrite(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}

// Only file transport is permitted, including for the real production runner.
// The configured HTTPS repository is rewritten solely in this test's Git config.
func pagesTestOrigin(t *testing.T) (a *App, author, origin string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	a, _ = newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TitleEN: "Enemy", PosterURL: "https://cdn.example/enemy", LocalPosterPath: "private-poster.jpg"}})
	origin = filepath.Join(root, "origin.git")
	author = filepath.Join(root, "author")
	originPath := filepath.ToSlash(origin)
	if !strings.HasPrefix(originPath, "/") {
		originPath = "/" + originPath
	}
	originURL := (&url.URL{Scheme: "file", Path: originPath}).String()
	for _, pair := range [][2]string{
		{"user.name", "Pages Test"}, {"user.email", "pages@example.invalid"}, {"core.autocrlf", "false"},
		{"url." + originURL + ".insteadOf", a.cfg.GithubURL},
	} {
		pagesTestGit(t, root, "config", "--global", pair[0], pair[1])
	}
	branch := a.cfg.GitHubPagesBranch
	pagesTestGit(t, root, "init", "--bare", "-b", branch, origin)
	pagesTestGit(t, root, "init", "-b", branch, author)
	pagesTestWrite(t, filepath.Join(author, "keep.txt"), "remote-only\n")
	pagesTestGit(t, author, "add", "keep.txt")
	pagesTestGit(t, author, "commit", "-m", "Initial remote")
	pagesTestGit(t, author, "remote", "add", "origin", origin)
	pagesTestGit(t, author, "push", "origin", branch)
	return
}

func TestPagesPublishesFromAnyDirectory(t *testing.T) {
	a, author, origin := pagesTestOrigin(t)
	plain := t.TempDir()
	unrelated := t.TempDir()
	pagesTestGit(t, unrelated, "init", "-b", "unrelated")
	pagesTestGit(t, unrelated, "commit", "--allow-empty", "-m", "Unrelated")
	stale := t.TempDir()
	pagesTestGit(t, plain, "clone", origin, stale)
	pagesTestGit(t, stale, "commit", "--allow-empty", "-m", "Unpublished local commit")
	pagesTestGit(t, author, "commit", "--allow-empty", "-m", "Advance remote")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	run := a.gitRunner
	var clones []string
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if args[0] == "clone" {
			clones = append(clones, dir)
		}
		out, err := run(ctx, dir, name, args...)
		if args[0] == "clone" && err == nil && pagesTestGit(t, dir, "rev-parse", "--is-shallow-repository") != "true" {
			t.Fatal("expected a shallow clone")
		}
		return out, err
	}
	t.Setenv("GIT_DIR", filepath.Join(stale, ".git"))
	t.Setenv("GIT_WORK_TREE", stale)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(stale, ".git", "index"))
	for _, dir := range []string{plain, unrelated, stale} {
		t.Chdir(dir)
		pagesTestWrite(t, filepath.Join(dir, "index.html"), "local work")
		var before, status string
		if dir != plain {
			pagesTestGit(t, dir, "add", "index.html")
			before = pagesTestGit(t, dir, "rev-parse", "HEAD")
			status = pagesTestGit(t, dir, "status", "--porcelain")
		}
		parent := pagesTestGit(t, origin, "rev-parse", "HEAD")
		if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{{Filename: fmt.Sprintf("Film-%d.mkv", len(clones)), TitleEN: "Film"}}); err != nil {
			t.Fatal(err)
		}
		ok, msg := a.syncToGitHub(t.Context())
		if !ok {
			t.Fatal(msg)
		}
		if got := pagesTestGit(t, origin, "rev-parse", "HEAD^"); got != parent {
			t.Fatalf("parent %s, want %s", got, parent)
		}
		if got := pagesTestGit(t, origin, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); got != "index.html" {
			t.Fatal(got)
		}
		html := pagesTestGit(t, origin, "show", "HEAD:index.html")
		if !strings.Contains(html, "https://cdn.example/enemy") || strings.Contains(html, "private-poster.jpg") || strings.Contains(html, `base64,">`) {
			t.Fatal("mobile poster or embedded favicon missing")
		}
		data, err := os.ReadFile(filepath.Join(dir, "index.html"))
		if err != nil || string(data) != "local work" {
			t.Fatal("modified launch directory")
		}
		if dir != plain && (pagesTestGit(t, dir, "rev-parse", "HEAD") != before || pagesTestGit(t, dir, "status", "--porcelain") != status) {
			t.Fatal("modified foreign history or index")
		}
		if _, err := os.Stat(a.cfg.HTMLPath); !os.IsNotExist(err) {
			t.Fatal("local export changed")
		}
	}
	// Move the published timestamp into the past. Unchanged data must stay
	// a no-op across both a clock tick and a different process working directory.
	pagesTestGit(t, author, "pull", "--ff-only", "origin", a.cfg.GitHubPagesBranch)
	path := filepath.Join(author, "index.html")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`(📅 Оновлено: <strong>)[0-9.]+ о [0-9:]+`).ReplaceAllString(string(data), "${1}01.01.2000 о 00:01")
	if old == string(data) {
		t.Fatal("missing template timestamp")
	}
	pagesTestWrite(t, path, old)
	pagesTestGit(t, author, "commit", "-am", "Previously published")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	head := pagesTestGit(t, origin, "rev-parse", "HEAD")
	t.Chdir(plain)
	if ok, msg := a.syncToGitHub(t.Context()); !ok || !strings.Contains(msg, "актуальну") {
		t.Fatal(msg)
	}
	if pagesTestGit(t, origin, "rev-parse", "HEAD") != head {
		t.Fatal("created redundant commit")
	}
	if len(clones) != 4 {
		t.Fatalf("clones=%d", len(clones))
	}
	for _, dir := range clones {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("temporary clone remains")
		}
	}
}

func TestPagesConcurrentPush(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(fmt.Sprint("continuous=", always), func(t *testing.T) {
			a, author, origin := pagesTestOrigin(t)
			run := a.gitRunner
			var clones []string
			var pushes int
			var concurrentHead string
			a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				switch args[0] {
				case "clone":
					clones = append(clones, dir)
				case "push":
					pushes++
					if pushes == 1 || always {
						pagesTestGit(t, author, "commit", "--allow-empty", "-m", "Concurrent update")
						pagesTestGit(t, author, "push", "origin", "HEAD")
						concurrentHead = pagesTestGit(t, origin, "rev-parse", "HEAD")
					}
				}
				return run(ctx, dir, name, args...)
			}
			ok, msg := a.syncToGitHub(t.Context())
			if always {
				if ok || pushes != 3 || !strings.Contains(msg, "трьох") || pagesTestGit(t, origin, "rev-parse", "HEAD") != concurrentHead {
					t.Fatal(pushes, msg)
				}
			} else if !ok || pushes != 2 || pagesTestGit(t, origin, "rev-parse", "HEAD^") != concurrentHead {
				t.Fatal(pushes, msg)
			}
			if len(clones) != pushes {
				t.Fatalf("clones=%d pushes=%d", len(clones), pushes)
			}
			for _, dir := range clones {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatal("temporary clone remains")
				}
			}
		})
	}
}

func TestPagesRefusesRemoteIndexSymlink(t *testing.T) {
	a, author, origin := pagesTestOrigin(t)
	victim := filepath.Join(t.TempDir(), "keep.html")
	pagesTestWrite(t, victim, "untouched")
	// Create a Git symlink entry on Windows even without OS symlink privileges.
	target := filepath.Join(author, "link-target")
	pagesTestWrite(t, target, filepath.ToSlash(victim))
	blob := pagesTestGit(t, author, "hash-object", "-w", "--", target)
	pagesTestGit(t, author, "update-index", "--add", "--cacheinfo", "120000,"+blob+",index.html")
	pagesTestGit(t, author, "commit", "-m", "Index is a link")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	head := pagesTestGit(t, origin, "rev-parse", "HEAD")
	if ok, msg := a.syncToGitHub(t.Context()); ok || !strings.Contains(msg, "посилання") {
		t.Fatal(msg)
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "untouched" || pagesTestGit(t, origin, "rev-parse", "HEAD") != head {
		t.Fatal("symlink target or branch changed")
	}
}

func TestPagesFailureIsolation(t *testing.T) {
	a, _, origin := pagesTestOrigin(t)
	before := pagesTestGit(t, origin, "rev-parse", "HEAD")
	plain := t.TempDir()
	t.Chdir(plain)
	pagesTestWrite(t, filepath.Join(plain, "index.html"), "untouched")
	run := a.gitRunner
	for _, tc := range []struct{ label, stage, output, want string }{
		{"URL", "", "", "HTTPS"}, {"branch", "", "", "назва гілки"}, {"missing branch", "", "", "гілка"}, {"missing Git", "check-ref-format", "", "PATH"},
		{"auth", "clone", "fatal: Authentication failed", "автентифікації"}, {"network", "clone", "Could not resolve host", "мережі"},
		{"denied", "push", "Permission denied", "права"}, {"rejected", "push", "[remote rejected] (pre-receive hook declined)", "push"},
		{"commit", "commit", "fatal: unable to write index", "коміт"}, {"generate", "clone", "", "згенерувати"}, {"cancel", "clone", "", "скасовано"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			branch, remote := a.cfg.GitHubPagesBranch, a.cfg.GithubURL
			defer func() { a.cfg.GitHubPagesBranch = branch; a.cfg.GithubURL = remote }()
			switch tc.label {
			case "URL":
				a.cfg.GithubURL = "https://example.github.io/catalog"
			case "branch":
				a.cfg.GitHubPagesBranch = "bad..branch"
			case "missing branch":
				a.cfg.GitHubPagesBranch = "missing"
			}
			var dirs []string
			var pushes int
			a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if args[0] == "check-ref-format" {
					dirs = append(dirs, dir)
				}
				if args[0] == "push" {
					pushes++
				}
				if args[0] == tc.stage {
					switch tc.label {
					case "cancel":
						cancel()
						return nil, ctx.Err()
					case "generate":
						out, err := run(ctx, dir, name, args...)
						if err == nil {
							err = os.Mkdir(filepath.Join(dir, "index.html"), 0755)
						}
						return out, err
					case "missing Git":
						return run(ctx, dir, "movielist-test-missing-git", args...)
					default:
						return []byte(tc.output), pagesTestExit(1)
					}
				}
				return run(ctx, dir, name, args...)
			}
			if ok, msg := a.syncToGitHub(ctx); ok || !strings.Contains(msg, tc.want) {
				t.Fatal(msg)
			}
			if len(dirs) > 1 || tc.stage != "push" && pushes != 0 {
				t.Fatal("unexpected retry/push")
			}
			for _, dir := range dirs {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("clone remains")
				}
			}
			data, err := os.ReadFile(filepath.Join(plain, "index.html"))
			if err != nil || string(data) != "untouched" || pagesTestGit(t, origin, "rev-parse", "HEAD") != before {
				t.Fatal("side effects outside clone")
			}
		})
	}
}

func TestPagesShutdownCancelsBeforeDatabaseClose(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv"}})
	entered := make(chan string, 1)
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		entered <- dir
		<-ctx.Done()
		return nil, ctx.Err()
	}
	a.SyncToGitHub()
	dir := <-entered
	done := make(chan struct{})
	go func() { a.shutdown(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown blocked")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("clone remains after shutdown")
	}
	a.SyncToGitHub()
	a.wg.Wait()
}

// A child with its own live connection lets the test distinguish stopping the
// command from also stopping its transport/credential helper.
func TestPagesProcessTreeCancellation(t *testing.T) {
	switch os.Getenv("MOVIELIST_TEST_PAGES_PROCESS") {
	case "parent", "parent-exits":
		child := pagesTestProcessCommand(context.Background(), "child", os.Getenv("MOVIELIST_TEST_PAGES_ADDR"))
		child.Env = append(child.Env, "MOVIELIST_TEST_PAGES_PARENT="+strconv.Itoa(os.Getpid()))
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if os.Getenv("MOVIELIST_TEST_PAGES_PROCESS") == "parent-exits" {
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			if _, err := io.ReadFull(os.Stdin, b[:]); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	case "child":
		conn, err := net.DialTimeout("tcp", os.Getenv("MOVIELIST_TEST_PAGES_ADDR"), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintln(conn, os.Getenv("MOVIELIST_TEST_PAGES_PARENT"), os.Getpid()); err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	t.Run("active", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ln := pagesTestProcessListener(t)
		cmd := pagesTestProcessCommand(ctx, "parent", ln.Addr().String())
		done := make(chan error, 1)
		go func() {
			_, err := runPagesGitProcess(ctx, cmd)
			done <- err
		}()
		conn, _, _ := pagesTestAcceptProcess(t, ln)
		cancel()
		pagesTestAssertConnectionClosed(t, conn)
		pagesTestAssertWaitCanceled(t, done)
		if cmd.ProcessState == nil {
			t.Fatal("parent has no exit state")
		}
	})
	t.Run("early", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		cmd := pagesTestProcessCommand(ctx, "parent", "")
		if _, err := runPagesGitProcess(ctx, cmd); !errors.Is(err, context.Canceled) || cmd.Process != nil {
			t.Fatalf("pre-canceled command: process=%v err=%v", cmd.Process, err)
		}
	})
}

func TestPagesProcessCancellationCleansClone(t *testing.T) {
	a, _, _ := pagesTestOrigin(t)
	ln := pagesTestProcessListener(t)
	cloned := make(chan string, 1)
	run := a.gitRunner
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := run(ctx, dir, name, args...)
		if err != nil || args[0] != "clone" {
			return out, err
		}
		cloned <- dir
		cmd := pagesTestProcessCommand(ctx, "parent", ln.Addr().String())
		cmd.Dir = dir
		return runPagesGitProcess(ctx, cmd)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan string, 1)
	go func() {
		_, msg := a.syncToGitHub(ctx)
		done <- msg
	}()
	conn, _, _ := pagesTestAcceptProcess(t, ln)
	dir := <-cloned
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("expected real clone before cancellation: %v", err)
	}
	cancel()
	pagesTestAssertConnectionClosed(t, conn)
	select {
	case msg := <-done:
		if !strings.Contains(msg, "скасовано") {
			t.Fatal(msg)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("publication did not return after cancellation")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary clone remains: %v", err)
	}
}

func pagesTestProcessCommand(ctx context.Context, role, addr string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPagesProcessTreeCancellation$")
	cmd.Env = append(os.Environ(), "MOVIELIST_TEST_PAGES_PROCESS="+role, "MOVIELIST_TEST_PAGES_ADDR="+addr)
	cmd.WaitDelay = pagesGitWaitDelay
	return cmd
}

func pagesTestProcessListener(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func pagesTestAcceptProcess(t *testing.T, ln *net.TCPListener) (net.Conn, int, int) {
	t.Helper()
	_ = ln.SetDeadline(time.Now().Add(8 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var parentPID, childPID int
	if _, err := fmt.Fscanln(conn, &parentPID, &childPID); err != nil {
		t.Fatalf("read process readiness: %v", err)
	}
	return conn, parentPID, childPID
}

func pagesTestAssertConnectionClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var b [1]byte
	if _, err := conn.Read(b[:]); err == nil {
		t.Fatal("unexpected helper data")
	} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		t.Fatal("child process survived cancellation")
	}
}

func pagesTestAssertWaitCanceled(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errors.Is(err, context.Canceled) && !errors.As(err, &exitErr) {
			t.Fatalf("expected canceled or terminated process, got %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Wait did not return after cancellation")
	}
}

func TestPagesCommitIgnoresGlobalGPGSignAndStripsUnsafeGitEnv(t *testing.T) {
	a, _, origin := pagesTestOrigin(t)
	pagesTestGit(t, t.TempDir(), "config", "--global", "commit.gpgsign", "true")
	pagesTestGit(t, t.TempDir(), "config", "--global", "gpg.program", "movielist-nonexistent-gpg")
	t.Setenv("GIT_HTTP_EXTRAHEADER", "Authorization: Bearer leaked")
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("GIT_PROXY_COMMAND", "movielist-nonexistent-proxy")

	before := pagesTestGit(t, origin, "rev-parse", "HEAD")
	ok, msg := a.syncToGitHub(t.Context())
	if !ok {
		t.Fatalf("syncToGitHub failed with global commit.gpgsign=true: %s", msg)
	}
	after := pagesTestGit(t, origin, "rev-parse", "HEAD")
	if after == before {
		t.Fatal("expected new commit on origin")
	}
}

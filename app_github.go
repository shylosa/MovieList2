package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
	"movielist-app/internal/web"
)

var (
	pagesRepositoryPath   = regexp.MustCompile(`^/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/?$`)
	errPagesRemoteChanged = errors.New("віддалена гілка змінилася під час публікації")
)

const pagesGitWaitDelay = 2 * time.Second

func validPagesRepository(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#%\\") || !pagesRepositoryPath.MatchString(u.Path) {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	return host != "github.io" && !strings.HasSuffix(host, ".github.io") &&
		parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".." && parts[1] != ".git"
}

func runPagesGit(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	// Keep normal system/user credentials. Do not inherit a caller's repository,
	// index, object store or askpass program. Disable hooks and commit signing
	// in the disposable clone.
	cmd := exec.CommandContext(ctx, name, append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.askPass=", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "GIT_TRACE") {
			continue
		}
		switch key {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_INDEX_VERSION",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE",
			"GIT_NAMESPACE", "GIT_GRAFT_FILE", "GIT_REPLACE_REF_BASE", "GIT_QUARANTINE_PATH",
			"GIT_CONFIG", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_TEMPLATE_DIR",
			"GIT_ASKPASS", "SSH_ASKPASS", "GIT_CURL_VERBOSE",
			"GIT_HTTP_EXTRAHEADER", "GIT_SSL_NO_VERIFY", "GIT_EXEC_PATH", "GIT_PROXY_COMMAND":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "LC_ALL=C")
	cmd.WaitDelay = pagesGitWaitDelay
	return runPagesGitProcess(ctx, cmd)
}

func (a *App) syncToGitHub(ctx context.Context) (bool, string) {
	movies, err := a.db.GetAllMovies(ctx)
	if ctx.Err() != nil {
		return false, pagesContextMessage(ctx)
	}
	if err != nil {
		return false, "❌ Помилка читання БД: " + err.Error()
	}
	if len(movies) == 0 {
		return false, "⚠️ База порожня, нічого публікувати."
	}
	cfgPtr := a.configSnapshot()
	if cfgPtr == nil {
		return false, "❌ Конфігурація недоступна."
	}
	cfg := *cfgPtr
	if !validPagesRepository(cfg.GithubURL) {
		return false, "❌ github_url (settings.json) має містити HTTPS-адресу репозиторію у форматі https://host/owner/repo."
	}
	if cfg.GitHubPagesBranch == "" || strings.HasPrefix(cfg.GitHubPagesBranch, "-") ||
		cfg.GitHubPagesBranch == "HEAD" || cfg.GitHubPagesBranch == "@" || strings.ContainsRune(cfg.GitHubPagesBranch, 0) {
		return false, "❌ Некоректна назва гілки github_pages_branch (settings.json)."
	}
	const attempts = 3
	for attempt := 1; attempt <= attempts; attempt++ {
		changed, err := a.publishPagesAttempt(ctx, cfg, movies)
		switch {
		case ctx.Err() != nil:
			return false, pagesContextMessage(ctx)
		case err == nil && !changed:
			return true, "✅ GitHub Pages вже містить актуальну вітрину."
		case err == nil:
			return true, "✅ GitHub Pages оновлено!"
		case !errors.Is(err, errPagesRemoteChanged):
			return false, "❌ GitHub Pages: " + err.Error()
		case attempt < attempts:
			utils.LoggerWithTrace(ctx).Warn("github_pages_retry", slog.Int("attempt", attempt), slog.String("reason", "non-fast-forward"))
			a.logFront("Віддалена гілка змінилася. Повторюю публікацію зі свіжого клону.")
		}
	}
	return false, "❌ GitHub Pages: віддалена гілка змінювалася під час усіх трьох спроб. Повторіть синхронізацію пізніше."
}

func pagesContextMessage(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "❌ GitHub Pages: час очікування публікації вичерпано."
	}
	return "❌ Синхронізацію GitHub Pages скасовано."
}

func (a *App) publishPagesAttempt(ctx context.Context, cfg config.Config, movies []storage.Movie) (changed bool, err error) {
	dir, err := os.MkdirTemp("", "movielist-pages-")
	if err != nil {
		return false, errors.New("не вдалося створити тимчасовий каталог")
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
			utils.LoggerWithTrace(ctx).Error("github_pages_cleanup_failed", slog.String("error", safeGitDiagnostic(cleanupErr.Error())))
			switch {
			case changed:
				err = errors.New("вітрину опубліковано, але не вдалося прибрати тимчасовий клон")
			case err != nil:
				err = fmt.Errorf("%v. Також не вдалося прибрати тимчасовий клон", err)
			default:
				err = errors.New("не вдалося прибрати тимчасовий клон")
			}
		}
	}()

	run := func(command string, args ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := a.gitRunner(ctx, dir, "git", append([]string{command}, args...)...)
		if err == nil || ctx.Err() != nil {
			return out, err
		}
		if command == "diff" && gitExitOne(err) {
			return out, err
		}
		a.logGitFailure(command, out, err)
		if command == "commit" && unchangedGitCommit(out, err) {
			return out, err
		}
		return out, pagesGitError(command, out, err)
	}

	branch := cfg.GitHubPagesBranch
	if _, err := run("check-ref-format", "refs/heads/"+branch); err != nil {
		return false, err
	}
	if _, err := run("clone", "--depth", "1", "--single-branch", "--no-tags", "--template=", "--branch", branch, "--", cfg.GithubURL, "."); err != nil {
		return false, err
	}
	// --branch also accepts a tag. Require the requested local branch after clone.
	if _, err := run("show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return false, err
	}
	entry, err := run("ls-files", "--stage", "--", "index.html")
	if err != nil {
		return false, err
	}
	if len(entry) != 0 && !strings.HasPrefix(string(entry), "100644 ") && !strings.HasPrefix(string(entry), "100755 ") {
		return false, errors.New("неможливо згенерувати index.html поверх посилання чи підмодуля")
	}
	cfg.HTMLPath = filepath.Join(dir, "index.html")
	if info, err := os.Lstat(cfg.HTMLPath); err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		return false, errors.New("не вдалося згенерувати index.html: ціль не є звичайним файлом")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, errors.New("не вдалося перевірити цільовий index.html")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := web.Generate(&cfg, movies, true); err != nil {
		return false, errors.New("не вдалося згенерувати index.html")
	}
	if _, err := run("add", "-f", "--", "index.html"); err != nil {
		return false, err
	}
	// The existing template displays the generation minute. A clock tick alone
	// should leave the published HTML (including its actual update time) intact.
	const timestampLine = "^        <span>📅 Оновлено: <strong>[0-9]{2}\\.[0-9]{2}\\.[0-9]{4} о [0-9]{2}:[0-9]{2}</strong></span>$"
	if _, err := run("diff", "--cached", "--quiet", "--no-ext-diff", "-I"+timestampLine, "--", "index.html"); !gitExitOne(err) {
		if err == nil {
			utils.LoggerWithTrace(ctx).Info("git_commit_no_changes")
		}
		return false, err
	}
	out, err := run("commit", "--only", "-m", "Update mobile showcase", "--", "index.html")
	if unchangedGitCommit(out, err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = run("push", "--porcelain", "--no-follow-tags", "origin", "HEAD:refs/heads/"+branch)
	return err == nil, err
}

func gitExitOne(err error) bool {
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func unchangedGitCommit(out []byte, err error) bool {
	if gitExitOne(err) {
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			if strings.TrimSpace(line) == "nothing to commit, working tree clean" || strings.TrimSpace(line) == "nothing to commit" {
				return true
			}
		}
	}
	return false
}

func pagesGitError(command string, out []byte, err error) error {
	msg := strings.ToLower(string(out))
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, exec.ErrDot):
		return errors.New(pagesGitUnavailable())
	case command == "check-ref-format":
		return errors.New("некоректна назва гілки github_pages_branch у settings.json")
	case command == "show-ref" || strings.Contains(msg, "remote branch") && strings.Contains(msg, "not found"):
		return errors.New("цільова гілка github_pages_branch відсутня у репозиторії")
	case strings.Contains(msg, "authentication failed"), strings.Contains(msg, "could not read username"), strings.Contains(msg, "terminal prompts disabled"), strings.Contains(msg, "error: 401"), strings.Contains(msg, "interactivity has been disabled"):
		return errors.New("помилка автентифікації. Перевірте збережені облікові дані Git")
	case strings.Contains(msg, "error: 403"), strings.Contains(msg, "permission denied"), strings.Contains(msg, "denied to"), strings.Contains(msg, "protected branch"), strings.Contains(msg, "repository rule"):
		return errors.New("доступ заборонено. Перевірте права на репозиторій та правила цільової гілки")
	case strings.Contains(msg, "repository") && strings.Contains(msg, "not found"):
		return errors.New("репозиторій недоступний. Перевірте github_url у settings.json і права читання")
	case strings.Contains(msg, "could not resolve"), strings.Contains(msg, "failed to connect"), strings.Contains(msg, "timed out"), strings.Contains(msg, "connection reset"), strings.Contains(msg, "unable to access"):
		return errors.New("помилка мережі під час зв’язку з Git-сервером")
	case command == "commit":
		return errors.New("не вдалося створити коміт. Перевірте ім’я й email автора Git та діагностику в журналі")
	case command == "push":
		for line := range strings.SplitSeq(msg, "\n") {
			fields := strings.Split(strings.TrimSpace(line), "\t")
			if len(fields) != 3 || fields[0] != "!" {
				continue
			}
			switch fields[2] {
			case "[rejected] (non-fast-forward)", "[rejected] (fetch first)":
				return errPagesRemoteChanged
			case "[remote rejected] (failed to update ref)":
				if strings.Contains(msg, "cannot lock ref") && strings.Contains(msg, "but expected") {
					return errPagesRemoteChanged
				}
			}
		}
		return errors.New("сервер відхилив push або передавання перервалось. Подробиці у журналі Git")
	}
	return fmt.Errorf("команда git %s завершилася помилкою. Подробиці у журналі Git", command)
}

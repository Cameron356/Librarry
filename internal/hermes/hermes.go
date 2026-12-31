// Package hermes registers the biweekly series-watch cron job via the Hermes CLI.
package hermes

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
)

const (
	JobName         = "Book-acquire series watch"
	DefaultSchedule = "0 9 1,15 * *"
)

type Job struct {
	ID     string
	Name   string
	Status string
}

var (
	jobLineRe  = regexp.MustCompile(`^\s{2}([0-9a-f]{8,})\s+\[(\w+)\]`)
	nameLineRe = regexp.MustCompile(`^\s*Name:\s*(.*)$`)
)

func PeakNote(schedule, provider string) *string {
	if strings.ToLower(provider) != "deepseek" {
		return nil
	}
	parts := strings.Fields(schedule)
	if len(parts) < 5 || !isAllDigits(parts[1]) {
		return nil
	}
	localH, _ := strconv.Atoi(parts[1])
	localH = localH % 24
	_, offSec := time.Now().Zone()
	offs := offSec / 3600
	utcH := ((localH-offs)%24 + 24) % 24
	inPeak := (1 <= utcH && utcH < 4) || (6 <= utcH && utcH < 10)
	minutes := 0
	if isAllDigits(parts[0]) {
		minutes, _ = strconv.Atoi(parts[0])
	}
	label := pad2(localH) + ":" + pad2(minutes) + " local = " + pad2(utcH) + ":00 UTC"
	if inPeak {
		s := "WARN DeepSeek peak pricing window (01:00-04:00 / 06:00-10:00 UTC, Mon-Fri) — " +
			label + "; pick an off-peak hour with --schedule"
		return &s
	}
	s := "OK off-peak for DeepSeek — " + label + " (peak is 01:00-04:00 / 06:00-10:00 UTC)"
	return &s
}

func pad2(n int) string {
	s := strconv.Itoa(n)
	if len(s) < 2 {
		return "0" + s
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func FindHermes(explicit string) string {
	if explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit
		}
		if p, err := exec.LookPath(explicit); err == nil {
			return p
		}
		return ""
	}
	if p, err := exec.LookPath("hermes"); err == nil {
		return p
	}
	return ""
}

func HermesHome() string {
	if env := os.Getenv("HERMES_HOME"); env != "" {
		return config.ExpandUser(env)
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".hermes")
}

func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

var (
	provRe = regexp.MustCompile(`(?m)^\s*provider:\s*(\S+)`)
	defRe  = regexp.MustCompile(`(?m)^\s*default:\s*(\S+)`)
)

func DefaultModel(hermesHomeDir string) (*string, *string) {
	base := hermesHomeDir
	if base == "" {
		base = HermesHome()
	}
	cfgPath := filepath.Join(base, "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, nil
	}
	text := string(raw)
	// Minimal YAML read: look inside a top-level `model:` block first.
	var prov, mod *string
	inModel := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if !indented {
			if strings.HasPrefix(trimmed, "model:") {
				inModel = true
				continue
			}
			if inModel {
				break
			}
			continue
		}
		if inModel {
			if strings.HasPrefix(trimmed, "provider:") {
				v := stripQuotes(strings.TrimSpace(strings.TrimPrefix(trimmed, "provider:")))
				prov = &v
			} else if strings.HasPrefix(trimmed, "default:") {
				v := stripQuotes(strings.TrimSpace(strings.TrimPrefix(trimmed, "default:")))
				mod = &v
			}
		}
	}
	if prov != nil && mod != nil {
		return prov, mod
	}
	// Regex fallback (matches Python's no-PyYAML path)
	if prov == nil {
		if m := provRe.FindStringSubmatch(text); m != nil {
			v := stripQuotes(m[1])
			prov = &v
		}
	}
	if mod == nil {
		if m := defRe.FindStringSubmatch(text); m != nil {
			v := stripQuotes(m[1])
			mod = &v
		}
	}
	return prov, mod
}

func BuildWatchPrompt(cfgPath, repoDir string) string {
	cfg := cfgPath
	repo := repoDir
	bin := "./book-acquire"
	if repoDir != "" {
		cand := filepath.Join(repoDir, "librarry")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			bin = cand
		}
	}
	return "You are the biweekly book-acquire series watch.\n" +
		"Config: " + cfg + "\n" +
		"Repo:   " + repo + "\n" +
		"Run every command from " + repo + " as: " + bin + " --config " + cfg + " <cmd>\n\n" +
		"1. Run `" + bin + " --config " + cfg + " watch list` to see the watched " +
		"series (series, author, last_num, match tokens).\n" +
		"2. Run `" + bin + " --config " + cfg + " watch scan --json` — that is a " +
		"keyword search of the ebook source (libgen) and is NOISY: bundles, omnibuses, " +
		"novellas, spin-offs, other editions and books we already own can appear. " +
		"Treat every result as a lead only.\n" +
		"3. For each lead (and for any watched series where you know a new volume is " +
		"due) use web search to confirm it is a real, new, single volume in that " +
		"series — right title, right number, right author — that we do not own yet. " +
		"Compare the number against the watchlist's last_num. Drop novellas, boxed " +
		"sets and samplers unless the owner has asked for them.\n" +
		"4. For each CONFIRMED new volume, queue it and run the pipeline:\n" +
		"     " + bin + " --config " + cfg + " add --series \"<series>\" --num <next> " +
		"--title \"<clean title>\" --author \"<author>\"\n" +
		"     " + bin + " --config " + cfg + " watch add --series \"<series>\" " +
		"--author \"<author>\" --last-num <next>\n" +
		"     " + bin + " --config " + cfg + " run --no-zlib\n" +
		"   Never queue a title you did not confirm. If the run reports missing or " +
		"failed, leave the item in the queue for a later retry and note it.\n" +
		"5. Reply with a short report (under 150 words): new volumes found (series, " +
		"number, title, grabbed or not), anything announced but not yet obtainable, " +
		"or \"no new volumes\" if there is nothing.\n"
}

func runCmd(cmd []string, timeout int) (int, string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	var out, errb bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errb
	err := c.Run()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return 124, out.String(), "hermes command timed out"
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out.String(), errb.String()
		}
		return 127, "", "hermes command not found"
	}
	return 0, out.String(), errb.String()
}

func ParseJobs(listing string) []Job {
	jobs := []Job{}
	cur := -1
	for _, line := range strings.Split(listing, "\n") {
		if m := jobLineRe.FindStringSubmatch(line); m != nil {
			jobs = append(jobs, Job{ID: m[1], Status: m[2], Name: ""})
			cur = len(jobs) - 1
			continue
		}
		if cur >= 0 {
			if m2 := nameLineRe.FindStringSubmatch(line); m2 != nil {
				jobs[cur].Name = strings.TrimSpace(m2[1])
			}
		}
	}
	return jobs
}

func FindJob(jobs []Job, name string) *Job {
	low := strings.ToLower(name)
	for i := range jobs {
		if strings.ToLower(strings.TrimSpace(jobs[i].Name)) == low {
			return &jobs[i]
		}
	}
	return nil
}

func strContent(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func Initiate(hermesPath, cfgPath, repoDir string, provider, model *string, schedule, deliver string, force bool, log func(string)) int {
	if log == nil {
		log = func(string) {}
	}
	if schedule == "" {
		schedule = DefaultSchedule
	}
	rc, out, err := runCmd([]string{hermesPath, "cron", "list"}, 120)
	if rc != 0 {
		text := strings.TrimSpace(err)
		if text == "" {
			text = strings.TrimSpace(out)
		}
		log("FAIL hermes cron list: " + trunc(text, 200))
		return 1
	}
	jobs := ParseJobs(out)
	existing := FindJob(jobs, JobName)
	if existing != nil && !force {
		log("hermes cron job already exists: " + existing.ID + " (" + existing.Name + ") — use --force to recreate")
		return 0
	}
	if existing != nil && force {
		r2, o2, e2 := runCmd([]string{hermesPath, "cron", "remove", existing.ID}, 120)
		if r2 != 0 {
			text := strings.TrimSpace(e2)
			if text == "" {
				text = strings.TrimSpace(o2)
			}
			log("FAIL removing old job: " + trunc(text, 200))
			return 1
		}
		log("removed old job " + existing.ID)
	}
	dprov, dmodel := DefaultModel("")
	prov := strContent(provider)
	if prov == "" {
		prov = strContent(dprov)
	}
	mod := strContent(model)
	if mod == "" {
		mod = strContent(dmodel)
	}
	if prov == "" || mod == "" {
		log("FAIL could not determine a Hermes provider/model — pass --provider and --model")
		return 1
	}
	prompt := BuildWatchPrompt(cfgPath, repoDir)
	cmd := []string{hermesPath, "cron", "create", schedule, prompt,
		"--name", JobName, "--provider", prov, "--model", mod, "--pin",
		"--deliver", deliver, "--workdir", repoDir}
	rc, out, err = runCmd(cmd, 180)
	text := out
	if err != "" {
		text += "\n" + err
	}
	lines := []string{}
	for _, ln := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, ln)
		}
	}
	tailLines := lines
	if len(tailLines) > 3 {
		tailLines = tailLines[len(tailLines)-3:]
	}
	tail := strings.Join(tailLines, "\n")
	log("hermes cron create: rc=" + strconv.Itoa(rc) + " " + trunc(tail, 400))
	if rc != 0 {
		return 1
	}
	_, out2, _ := runCmd([]string{hermesPath, "cron", "list"}, 120)
	job := FindJob(ParseJobs(out2), JobName)
	if job != nil {
		log("OK Hermes watch job: " + job.ID + " — " + job.Name + " — schedule " + schedule +
			" — provider " + prov + "/" + mod)
		if note := PeakNote(schedule, prov); note != nil {
			log(*note)
		}
		return 0
	}
	log("FAIL job was created but is not in `hermes cron list` — check `hermes cron list`")
	return 1
}

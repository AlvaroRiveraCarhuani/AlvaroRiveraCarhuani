// Command gen renders the two profile banners (Catppuccin dark/light) into assets/.
//
// It reads live numbers from the public GitHub REST API — public non-fork repositories,
// the most recently pushed repository and the real language byte distribution — and
// degrades to a clean, plausible dataset when the network or the rate limit is unavailable
// (typical for unauthenticated local runs).
//
// Standard library only. Usage:
//
//	GITHUB_TOKEN=$(gh auth token) go run ./cmd/gen
package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	user      = "AlvaroRiveraCarhuani"
	apiBase   = "https://api.github.com"
	userAgent = "AlvaroRiveraCarhuani-profile-banners"
	timeout   = 20 * time.Second

	// maxLanguageLookups caps the number of /languages calls (one per repository).
	maxLanguageLookups = 50
)

// ---------------------------------------------------------------- GitHub API

type repo struct {
	Name     string    `json:"name"`
	Fork     bool      `json:"fork"`
	PushedAt time.Time `json:"pushed_at"`
}

type github struct {
	http  *http.Client
	token string
}

func newGitHub() *github {
	return &github{http: &http.Client{Timeout: timeout}, token: os.Getenv("GITHUB_TOKEN")}
}

func (g *github) get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", userAgent)
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}

	res, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", path, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// repositories returns the public non-fork repositories owned by user.
func (g *github) repositories() ([]repo, error) {
	var all []repo
	for page := 1; page <= 3; page++ {
		var batch []repo
		path := fmt.Sprintf("/users/%s/repos?per_page=100&type=owner&page=%d", user, page)
		if err := g.get(path, &batch); err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}

	kept := all[:0]
	for _, r := range all {
		if !r.Fork {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// languages sums the byte count per language across repositories.
func (g *github) languages(repos []repo) (map[string]int, error) {
	totals := make(map[string]int)
	lookups, failures := 0, 0

	for _, r := range repos {
		if lookups >= maxLanguageLookups {
			break
		}
		lookups++

		var byLang map[string]int
		err := g.get(fmt.Sprintf("/repos/%s/%s/languages", user, r.Name), &byLang)
		if err != nil {
			failures++
			continue
		}
		for name, bytes := range byLang {
			totals[name] += bytes
		}
	}

	if len(totals) == 0 {
		return nil, fmt.Errorf("no language data (lookups=%d, failures=%d)", lookups, failures)
	}
	return totals, nil
}

// ---------------------------------------------------------------- telemetry

type language struct {
	Name  string
	Pct   int     // displayed percentage
	Share float64 // normalized share of the top 5, used for the bar width
}

type telemetry struct {
	Repos  int
	Latest string
	Date   string
	Langs  []language
	Live   bool // true when every metric came from the API
}

type langPair struct {
	name  string
	pct   int
	share float64
}

// fallback is used when the API is unreachable or rate-limited.
var fallback = struct {
	repos  int
	latest string
	langs  []langPair
}{
	repos:  12,
	latest: "SOLV_PG",
	langs: []langPair{
		{"Go", 52, 0},
		{"TypeScript", 21, 0},
		{"C#", 12, 0},
		{"Python", 9, 0},
		{"HTML", 6, 0},
	},
}

func withShares(pairs []langPair) []language {
	total := 0.0
	for _, p := range pairs {
		total += float64(p.pct)
	}
	out := make([]language, 0, len(pairs))
	for _, p := range pairs {
		share := 0.0
		if total > 0 {
			share = float64(p.pct) / total
		}
		out = append(out, language{Name: p.name, Pct: p.pct, Share: share})
	}
	return out
}

func topLanguages(totals map[string]int, limit int) []langPair {
	type kv struct {
		name  string
		bytes int
	}
	list := make([]kv, 0, len(totals))
	sum := 0
	for name, bytes := range totals {
		list = append(list, kv{name, bytes})
		sum += bytes
	}
	if sum == 0 {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].bytes == list[j].bytes {
			return list[i].name < list[j].name
		}
		return list[i].bytes > list[j].bytes
	})
	if len(list) > limit {
		list = list[:limit]
	}

	pairs := make([]langPair, 0, len(list))
	for _, item := range list {
		pairs = append(pairs, langPair{name: item.name, pct: int(float64(item.bytes)/float64(sum)*100 + 0.5)})
	}
	return pairs
}

// boliviaDate returns today's date in Bolivia (UTC-4, no DST).
func boliviaDate() string {
	return time.Now().In(time.FixedZone("UTC-4", -4*60*60)).Format("2006-01-02")
}

// truncate keeps the statusline inside the banner when a repo name is unusually long.
func truncate(s string, max int) string {
	if len([]rune(s)) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

func collect() telemetry {
	t := telemetry{Date: boliviaDate(), Live: true}
	gh := newGitHub()

	repos, err := gh.repositories()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: repositories: %v (using fallback)\n", err)
		t.Live = false
		t.Repos = fallback.repos
		t.Latest = fallback.latest
	}

	if len(repos) > 0 {
		t.Repos = len(repos)
		sorted := append([]repo(nil), repos...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].PushedAt.After(sorted[j].PushedAt) })
		t.Latest = truncate(sorted[0].Name, 28)
	}

	pairs := fallback.langs
	if len(repos) > 0 {
		if totals, err := gh.languages(repos); err != nil {
			fmt.Fprintf(os.Stderr, "warn: languages: %v (using fallback)\n", err)
			t.Live = false
		} else if derived := topLanguages(totals, 5); len(derived) > 0 {
			pairs = derived
		}
	}
	t.Langs = withShares(pairs)
	return t
}

// ---------------------------------------------------------------- rendering

type palette struct {
	name                          string
	bg, border, rule, text, muted string
	key, prompt, highlight        string
	series                        [5]string
}

var mocha = palette{
	name:      "dark",
	bg:        "#1e1e2e",
	border:    "#313244",
	rule:      "#313244",
	text:      "#cdd6f4",
	muted:     "#9399b2",
	key:       "#89b4fa",
	prompt:    "#a6e3a1",
	highlight: "#a6e3a1",
	series:    [5]string{"#89b4fa", "#a6e3a1", "#f9e2af", "#fab387", "#cba6f7"},
}

var latte = palette{
	name:      "light",
	bg:        "#eff1f5",
	border:    "#ccd0da",
	rule:      "#ccd0da",
	text:      "#4c4f69",
	muted:     "#6c6f85",
	key:       "#1e66f5",
	prompt:    "#40a02b",
	highlight: "#40a02b",
	series:    [5]string{"#1e66f5", "#40a02b", "#df8e1d", "#fe640b", "#8839ef"},
}

// Layout (viewBox units).
const (
	canvasW = 840
	canvasH = 355

	padX = 28
	keyX = 28
	valX = 144 // extra breathing room so "experience:" never touches its value

	firstLineY = 74
	lineStep   = 26

	dividerY = 248
	barY     = 258
	barH     = 12
	legendY  = 292
	statusY  = 312
	promptY  = 334

	fontSize       = 13.5
	smallFontSize  = 11.5
	approxCharW    = 8.13 // monospace advance at fontSize, only used for the cursor
	promptText     = "alvaro@cochabamba:~$ "
	topPrompt      = "cat profile.yml"
	windowTitle    = "zsh — alvaro@cochabamba:~"
	dashSeparators = "&#160;&#160;│&#160;&#160;"
)

type line struct{ key, value, class string }

func contentLines() []line {
	return []line{
		{"role:", "Backend &amp; Full-Stack Developer", ""},
		{"focus:", "Linux Services, Containers &amp; Enterprise Web (.NET / Go)", ""},
		{"stack:", "C# (.NET 8) | Go 1.26 | Angular 19/22 | Python (FastAPI)", ""},
		{"infra:", "Docker (cgroups v2) | Linux | Traefik v3 | PostgreSQL | SQL Server", ""},
		{"experience:", "Software Developer Intern @ IATec (TimesheetNet, PulseBoard)", ""},
		{"flagship:", "SOLV — On-Premise Virtual Lab Orchestrator", "highlight"},
	}
}

func render(p palette, t telemetry) string {
	var b strings.Builder

	style := fmt.Sprintf(`
    .win    { fill: %s; stroke: %s; stroke-width: 1.5; }
    .rule   { stroke: %s; stroke-width: 1; }
    .title  { fill: %s; font-size: %gpx; }
    .txt    { fill: %s; font-size: %gpx; }
    .key    { fill: %s; }
    .prompt { fill: %s; }
    .highlight { fill: %s; }
    .muted  { fill: %s; font-size: %gpx; }
    .cursor { fill: %s; animation: blink 1.1s steps(1, end) infinite; }
    .s1 { fill: %s; } .s2 { fill: %s; } .s3 { fill: %s; } .s4 { fill: %s; } .s5 { fill: %s; }
    .b1 { fill: %s; } .b2 { fill: %s; } .b3 { fill: %s; } .b4 { fill: %s; } .b5 { fill: %s; }

    .line { animation: rise .5s ease-out backwards; }
    .d1 { animation-delay: .15s; } .d2 { animation-delay: .30s; }
    .d3 { animation-delay: .45s; } .d4 { animation-delay: .60s; }
    .d5 { animation-delay: .75s; } .d6 { animation-delay: .90s; }
    .d7 { animation-delay: 1.05s; } .d8 { animation-delay: 1.20s; }

    @keyframes rise { from { opacity: 0; transform: translateY(5px); } }
    @keyframes blink { 0%%, 55%% { opacity: 1; } 56%%, 100%% { opacity: 0; } }
    @media (prefers-reduced-motion: reduce) { .line, .cursor { animation: none; } }
`,
		p.bg, p.border, p.rule, p.muted, smallFontSize, p.text, fontSize,
		p.key, p.prompt, p.highlight, p.muted, smallFontSize, p.prompt,
		p.series[0], p.series[1], p.series[2], p.series[3], p.series[4],
		p.series[0], p.series[1], p.series[2], p.series[3], p.series[4],
	)

	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 840 355" width="840" height="355"`)
	b.WriteString("\n     role=\"img\" aria-labelledby=\"ttl dsc\"\n")
	b.WriteString("     font-family=\"'JetBrains Mono', 'Fira Code', ui-monospace, SFMono-Regular, Menlo, monospace\">\n")

	// Title + description stay generic so screen readers get the meaning, not the ink.
	b.WriteString("  <title id=\"ttl\">Terminal profile — Alvaro Regulo Rivera Carhuani</title>\n")
	b.WriteString("  <desc id=\"dsc\">Terminal window running cat profile.yml: backend and full-stack developer profile, ")
	b.WriteString("language distribution and repository telemetry.</desc>\n")
	b.WriteString("  <style>" + style + "  </style>\n\n")

	b.WriteString(fmt.Sprintf("  <rect class=\"win\" x=\"1\" y=\"1\" width=\"%d\" height=\"%d\" rx=\"12\"/>\n", canvasW-2, canvasH-2))
	for i, cx := range []int{24, 42, 60} {
		b.WriteString(fmt.Sprintf("  <circle class=\"b%d\" cx=\"%d\" cy=\"26\" r=\"5\"/>\n", i+1, cx))
	}
	b.WriteString(fmt.Sprintf("  <text class=\"title\" x=\"%d\" y=\"31\" text-anchor=\"middle\">%s</text>\n", canvasW/2, windowTitle))
	b.WriteString(fmt.Sprintf("  <line class=\"rule\" x1=\"1\" y1=\"46\" x2=\"%d\" y2=\"46\"/>\n\n", canvasW-1))

	// Prompt that types the profile.
	b.WriteString("  <g class=\"line d1\">\n")
	b.WriteString(fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan><tspan>%s</tspan></text>\n",
		firstLineY, padX, promptText, topPrompt))
	b.WriteString("  </g>\n\n")

	for i, l := range contentLines() {
		class := "txt"
		valueClass := ""
		if l.class != "" {
			valueClass = " class=\"" + l.class + "\""
		}
		b.WriteString(fmt.Sprintf("  <g class=\"line d%d\">\n", i+2))
		b.WriteString(fmt.Sprintf("    <text%s y=\"%d\"><tspan x=\"%d\" class=\"key\">%s</tspan><tspan x=\"%d\"%s>%s</tspan></text>\n",
			` class="`+class+`"`, firstLineY+lineStep*(i+1), keyX, l.key, valX, valueClass, l.value))
		b.WriteString("  </g>\n\n")
	}

	// tmux-like telemetry panel.
	b.WriteString(fmt.Sprintf("  <line class=\"rule\" x1=\"1\" y1=\"%d\" x2=\"%d\" y2=\"%d\"/>\n", dividerY, canvasW-1, dividerY))
	b.WriteString(languageBar(p, t.Langs))
	b.WriteString(legend(p, t.Langs))
	b.WriteString(statusLine(t))
	b.WriteString(bottomPrompt(p))

	b.WriteString("</svg>\n")
	return b.String()
}

func languageBar(p palette, langs []language) string {
	var b strings.Builder

	barW := float64(canvasW - 2*padX)
	const gap = 2.0
	usable := barW - gap*float64(max(0, len(langs)-1))

	b.WriteString(fmt.Sprintf("  <clipPath id=\"barclip\"><rect x=\"%d\" y=\"%d\" width=\"%.0f\" height=\"%d\" rx=\"6\"/></clipPath>\n",
		padX, barY, barW, barH))
	b.WriteString("  <g clip-path=\"url(#barclip)\">\n")
	b.WriteString(fmt.Sprintf("    <rect x=\"%d\" y=\"%d\" width=\"%.0f\" height=\"%d\" fill=\"%s\" opacity=\".25\"/>\n",
		padX, barY, barW, barH, p.border))

	x := float64(padX)
	for i, l := range langs {
		w := l.Share * usable
		if i == len(langs)-1 {
			w = float64(canvasW-padX) - x // absorb rounding so the bar closes flush
		}
		b.WriteString(fmt.Sprintf("    <rect class=\"b%d\" x=\"%.2f\" y=\"%d\" width=\"%.2f\" height=\"%d\"/>\n",
			i+1, x, barY, w, barH))
		x += w + gap
	}
	b.WriteString("  </g>\n\n")
	return b.String()
}

func legend(p palette, langs []language) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\">", legendY, padX))
	for i, l := range langs {
		if i > 0 {
			b.WriteString(`<tspan xml:space="preserve"> · </tspan>`)
		}
		b.WriteString(fmt.Sprintf(`<tspan class="s%d">%s %d%%</tspan>`, i+1, html.EscapeString(l.Name), l.Pct))
	}
	b.WriteString("</text>\n")
	return b.String()
}

func statusLine(t telemetry) string {
	return fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\">repos: %d%s latest: %s%s synced: %s (UTC-4)</text>\n",
		statusY, padX, t.Repos, dashSeparators, html.EscapeString(t.Latest), dashSeparators, t.Date)
}

func bottomPrompt(p palette) string {
	cursorX := float64(padX) + float64(len(promptText))*approxCharW + 2
	return fmt.Sprintf("  <g class=\"line d8\">\n") +
		fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan></text>\n",
			promptY, padX, promptText) +
		fmt.Sprintf("    <rect class=\"cursor\" x=\"%.1f\" y=\"%d\" width=\"8\" height=\"13\" rx=\"1\"/>\n", cursorX, promptY-11) +
		"  </g>\n"
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------- entry point

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func main() {
	t := collect()

	if err := writeFile("assets/terminal-dark.svg", render(mocha, t)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if err := writeFile("assets/terminal-light.svg", render(latte, t)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	mode := "live"
	if !t.Live {
		mode = "fallback"
	}
	parts := make([]string, 0, len(t.Langs))
	for _, l := range t.Langs {
		parts = append(parts, fmt.Sprintf("%s %d%%", l.Name, l.Pct))
	}
	fmt.Printf("assets/terminal-{dark,light}.svg written (%s)\n", mode)
	fmt.Printf("  repos: %d  latest: %s  synced: %s (UTC-4)\n", t.Repos, t.Latest, t.Date)
	fmt.Printf("  languages: %s\n", strings.Join(parts, " · "))
}

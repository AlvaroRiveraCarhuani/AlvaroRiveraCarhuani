// Command gen renders the single custom panel of the profile README into assets/.
//
//	assets/terminal-dark.svg   GitHub dark surfaces: #0d1117 body, #161b22 title bar
//	assets/terminal-light.svg  GitHub light surfaces: #ffffff body, #f6f8fa title bar
//	assets/proj-*.svg          one 16x16 stroke glyph per project entry in Selected Work
//
// Only the accents are Catppuccin (Mocha on dark, Latte on light), so the card sits on the
// page instead of looking like a sticker glued on top of it.
//
// Standard library only. Typical usage:
//
//	go run ./cmd/gen
//	GITHUB_TOKEN=$(gh auth token) go run ./cmd/gen   # only raises the REST rate limit
//
// Without a reachable API the card still renders: it falls back to the snapshot the
// authenticated run produced on 2026-12-01, so the numbers stay real, not fabricated.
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
	userAgent = "AlvaroRiveraCarhuani-profile-banner"
	timeout   = 20 * time.Second

	// maxLanguageLookups caps the number of /languages calls (one per repository).
	maxLanguageLookups = 50
)

// ---------------------------------------------------------------- GitHub REST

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
	return &github{http: &http.Client{Timeout: timeout}, token: apiToken()}
}

// apiToken prefers PROFILE_TOKEN (an optional personal token) over GITHUB_TOKEN, which is
// what GitHub Actions injects. Either one only raises the REST rate limit here.
func apiToken() string {
	for _, key := range []string{"PROFILE_TOKEN", "GITHUB_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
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

	// A partial tally would print a fake "Go 100%" bar, so any failed lookup voids the sample.
	if failures > 0 {
		return nil, fmt.Errorf("%d of %d language lookups failed; refusing a partial tally", failures, lookups)
	}
	if len(totals) == 0 {
		return nil, fmt.Errorf("no language data (lookups=%d)", lookups)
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

// fallback is used when the API is unreachable or rate-limited. The values are the snapshot
// the authenticated run produced on 2026-12-01, so a local run without a token still shows
// real numbers instead of a fabricated distribution.
var fallback = struct {
	repos  int
	latest string
	langs  []langPair
}{
	repos:  12,
	latest: "AlvaroRiveraCarhuani",
	langs: []langPair{
		{"Go", 39, 0},
		{"TypeScript", 27, 0},
		{"JavaScript", 12, 0},
		{"HTML", 9, 0},
		{"SCSS", 8, 0},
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

// truncate keeps the status line inside the card when a repo name is unusually long.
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

// ---------------------------------------------------------------- palettes

// palette separates surfaces (which follow GitHub's own theme so the card blends into the
// page) from accents (which stay Catppuccin so the card keeps a personality).
type palette struct {
	name                     string
	bg, panel, border, rule  string
	text, muted, key, prompt string
	highlight                string
	dots                     [3]string
	series                   [5]string
}

var mocha = palette{
	name:      "dark",
	bg:        "#0d1117",
	panel:     "#161b22",
	border:    "#30363d",
	rule:      "#21262d",
	text:      "#c9d1d9",
	muted:     "#8b949e",
	key:       "#89b4fa",
	prompt:    "#a6e3a1",
	highlight: "#a6e3a1",
	dots:      [3]string{"#f38ba8", "#f9e2af", "#a6e3a1"},
	series:    [5]string{"#89b4fa", "#a6e3a1", "#f9e2af", "#fab387", "#cba6f7"},
}

// Latte's raw accents sit around 3.4:1 on white, so the light palette uses their GitHub
// counterparts (all >= 5:1) instead of copying the Mocha ones.
var latte = palette{
	name:      "light",
	bg:        "#ffffff",
	panel:     "#f6f8fa",
	border:    "#d0d7de",
	rule:      "#d8dee4",
	text:      "#1f2328",
	muted:     "#59636e",
	key:       "#0969da",
	prompt:    "#1a7f37",
	highlight: "#1a7f37",
	dots:      [3]string{"#d20f39", "#df8e1d", "#40a02b"},
	series:    [5]string{"#0969da", "#1a7f37", "#9a6700", "#bc4c00", "#8250df"},
}

const fontStack = "font-family=\"'JetBrains Mono', 'Fira Code', ui-monospace, SFMono-Regular, Menlo, monospace\""

// ---------------------------------------------------------------- terminal card

// Card layout in viewBox units. The canvas matches the width GitHub gives a README image,
// so the type is set as large as the longest line allows instead of leaving dead space.
const (
	canvasW = 840
	canvasH = 352

	padX = 28
	keyX = 28
	valX = 152 // extra breathing room so "experience:"-length keys never touch their value

	titleBarY  = 46
	firstLineY = 76
	lineStep   = 28

	dividerY = 236
	barY     = 248
	barH     = 12
	legendY  = 284
	statusY  = 306
	promptY  = 330

	fontSize      = 15
	smallFontSize = 13
	approxCharW   = 8.85 // monospace advance at fontSize, only used to place the cursor

	promptText     = "alvaro@cochabamba:~$ "
	topPrompt      = "cat profile.yml"
	windowTitle    = "zsh — alvaro@cochabamba:~"
	dashSeparators = "&#160;│&#160;"
)

type line struct{ key, value, class string }

func contentLines() []line {
	return []line{
		{"role:", "Backend &amp; Full-Stack Developer", ""},
		{"focus:", "Linux Services, Containers &amp; Enterprise Web (.NET / Go)", ""},
		{"stack:", "C# (.NET 8) | Go 1.26 | Angular 19/22 | Python (FastAPI)", ""},
		{"infra:", "Docker (cgroups v2) | Linux | Traefik v3 | PostgreSQL | SQL Server", ""},
		{"flagship:", "SOLV — On-Premise Virtual Lab Orchestrator", "highlight"},
	}
}

func renderTerminal(p palette, t telemetry) string {
	styles := []string{
		fmt.Sprintf(".win    { fill: %s; stroke: %s; stroke-width: 1; }", p.bg, p.border),
		fmt.Sprintf(".head   { fill: %s; }", p.panel),
		fmt.Sprintf(".rule   { stroke: %s; stroke-width: 1; }", p.rule),
		fmt.Sprintf(".title  { fill: %s; font-size: %dpx; }", p.muted, smallFontSize),
		fmt.Sprintf(".txt    { fill: %s; font-size: %dpx; }", p.text, fontSize),
		fmt.Sprintf(".key    { fill: %s; }", p.key),
		fmt.Sprintf(".prompt { fill: %s; }", p.prompt),
		fmt.Sprintf(".highlight { fill: %s; }", p.highlight),
		fmt.Sprintf(".muted  { fill: %s; font-size: %dpx; }", p.muted, smallFontSize),
		fmt.Sprintf(".cursor { fill: %s; animation: blink 1.1s steps(1, end) infinite; }", p.prompt),
	}
	for i, c := range p.series {
		styles = append(styles, fmt.Sprintf(".s%d { fill: %s; } .b%d { fill: %s; }", i+1, c, i+1, c))
	}
	styles = append(styles, ".line { animation: rise .5s ease-out backwards; }")
	for i := 1; i <= 7; i++ {
		styles = append(styles, fmt.Sprintf(".d%d { animation-delay: %.2fs; }", i, 0.15*float64(i)))
	}
	styles = append(styles,
		"@keyframes rise { from { opacity: 0; transform: translateY(5px); } }",
		"@keyframes blink { 0%, 55% { opacity: 1; } 56%, 100% { opacity: 0; } }",
		"@media (prefers-reduced-motion: reduce) { .line, .cursor { animation: none; } }",
	)
	style := "\n    " + strings.Join(styles, "\n    ") + "\n  "

	var b strings.Builder
	b.WriteString(fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 %d %d\" width=\"%d\" height=\"%d\"",
		canvasW, canvasH, canvasW, canvasH))
	b.WriteString("\n     role=\"img\" aria-labelledby=\"ttl dsc\"\n     " + fontStack + ">\n")

	b.WriteString("  <title id=\"ttl\">Terminal profile — Alvaro Regulo Rivera Carhuani</title>\n")
	b.WriteString("  <desc id=\"dsc\">Terminal window running cat profile.yml: backend and full-stack developer profile, ")
	b.WriteString("language distribution and repository telemetry.</desc>\n")
	b.WriteString("  <style>" + style + "</style>\n\n")

	b.WriteString(fmt.Sprintf("  <rect class=\"win\" x=\"1\" y=\"1\" width=\"%d\" height=\"%d\" rx=\"12\"/>\n", canvasW-2, canvasH-2))
	b.WriteString(fmt.Sprintf("  <path class=\"head\" d=\"M1 13a12 12 0 0 1 12-12h%d a12 12 0 0 1 12 12v33H1z\"/>\n", canvasW-26))
	b.WriteString(fmt.Sprintf("  <line class=\"rule\" x1=\"1\" y1=\"%d\" x2=\"%d\" y2=\"%d\"/>\n", titleBarY, canvasW-1, titleBarY))
	for i, cx := range []int{24, 42, 60} {
		b.WriteString(fmt.Sprintf("  <circle cx=\"%d\" cy=\"26\" r=\"5\" fill=\"%s\"/>\n", cx, p.dots[i]))
	}
	b.WriteString(fmt.Sprintf("  <text class=\"title\" x=\"%d\" y=\"31\" text-anchor=\"middle\">%s</text>\n\n", canvasW/2, windowTitle))

	b.WriteString("  <g class=\"line d1\">\n")
	b.WriteString(fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan><tspan>%s</tspan></text>\n",
		firstLineY, padX, promptText, topPrompt))
	b.WriteString("  </g>\n\n")

	for i, l := range contentLines() {
		valueClass := ""
		if l.class != "" {
			valueClass = " class=\"" + l.class + "\""
		}
		b.WriteString(fmt.Sprintf("  <g class=\"line d%d\">\n", i+2))
		b.WriteString(fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"key\">%s</tspan><tspan x=\"%d\"%s>%s</tspan></text>\n",
			firstLineY+lineStep*(i+1), keyX, l.key, valX, valueClass, l.value))
		b.WriteString("  </g>\n\n")
	}

	b.WriteString(fmt.Sprintf("  <line class=\"rule\" x1=\"1\" y1=\"%d\" x2=\"%d\" y2=\"%d\"/>\n", dividerY, canvasW-1, dividerY))
	b.WriteString(languageBar(p, t.Langs))
	b.WriteString(legend(p, t.Langs))
	b.WriteString(statusLine(t))
	b.WriteString(bottomPrompt())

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
	b.WriteString(fmt.Sprintf("    <rect x=\"%d\" y=\"%d\" width=\"%.0f\" height=\"%d\" fill=\"%s\" opacity=\".35\"/>\n",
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

func bottomPrompt() string {
	cursorX := float64(padX) + float64(len(promptText))*approxCharW + 2
	return "  <g class=\"line d7\">\n" +
		fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan></text>\n",
			promptY, padX, promptText) +
		fmt.Sprintf("    <rect class=\"cursor\" x=\"%.1f\" y=\"%d\" width=\"8\" height=\"14\" rx=\"1\"/>\n", cursorX, promptY-12) +
		"  </g>\n"
}

// ---------------------------------------------------------------- project icons

// projectIcon is a 16x16 stroke glyph reused in both themes: one neutral gray (GitHub's
// own) stays legible on #0d1117 and on #ffffff, so the README needs no <picture> per icon.
type projectIcon struct {
	file string
	body string
}

var projectIcons = []projectIcon{
	{"proj-solv", `<rect x="2" y="2.4" width="12" height="3" rx="1.2"/><rect x="2" y="6.5" width="12" height="3" rx="1.2"/><rect x="2" y="10.6" width="12" height="3" rx="1.2"/>`},
	{"proj-tracker", `<rect x="1.7" y="2.6" width="12.6" height="10.8" rx="2"/><path d="M4.4 6.4l1.9 1.9-1.9 1.9"/><path d="M8.7 10.2h3.1"/>`},
	{"proj-stream", `<rect x="1.4" y="4" width="9.8" height="8" rx="2"/><path d="M11.2 7.3l3.2 1.9-3.2 1.9z"/>`},
	{"proj-enterprise", `<rect x="1.9" y="3" width="12.2" height="10.4" rx="2"/><path d="M1.9 6.6h12.2"/><path d="M5.3 1.8v2.4"/><path d="M10.7 1.8v2.4"/>`},
}

// iconStroke is GitHub's mid gray: 4.1:1 on #0d1117 and 3.6:1 on #ffffff, enough for a
// decorative glyph in either theme.
const iconStroke = "#7d8590"

func renderIcon(g projectIcon) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16" role="img" aria-hidden="true">` + "\n" +
		`  <g fill="none" stroke="` + iconStroke + `" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round">` + "\n" +
		"    " + g.body + "\n" +
		"  </g>\n" +
		"</svg>\n"
}

// ---------------------------------------------------------------- entry point

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}

func main() {
	t := collect()

	if err := writeFile("assets/terminal-dark.svg", renderTerminal(mocha, t)); err != nil {
		fatal(err)
	}
	if err := writeFile("assets/terminal-light.svg", renderTerminal(latte, t)); err != nil {
		fatal(err)
	}
	for _, g := range projectIcons {
		if err := writeFile("assets/"+g.file+".svg", renderIcon(g)); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("assets/proj-*.svg written (%d icons)\n", len(projectIcons))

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

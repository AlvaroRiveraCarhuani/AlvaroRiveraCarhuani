// Command gen renders the profile banner and the project glyphs into assets/.
//
//	assets/hero-dark.svg   840x185 banner on GitHub's dark surface (#0d1117)
//	assets/hero-light.svg  840x185 banner on GitHub's light surface (#f6f8fa)
//	assets/proj-*.svg      one 16x16 stroke glyph per Featured Work card
//
// Every colour in the banner is GitHub's own (surface, border, text, muted, accent, success)
// and the language dots are GitHub's language colours, so the banner reads as part of the
// README instead of a sticker glued on top of it.
//
// Standard library only. Typical usage:
//
//	go run ./cmd/gen
//	GITHUB_TOKEN=$(gh auth token) go run ./cmd/gen   # only raises the REST rate limit
//
// Without a reachable API the banner still renders: it falls back to the snapshot the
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

	// profileRepo is the README repository itself. It is excluded from the "latest project"
	// figure so the banner points at shipped code, not at the banner's own commits.
	profileRepo = user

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
	latest: "SOLV_PG",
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

// truncate keeps the status line inside the banner when a repo name is unusually long.
func truncate(s string, max int) string {
	if len([]rune(s)) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

func collect() telemetry {
	t := telemetry{Date: boliviaDate(), Live: true, Repos: fallback.repos, Latest: fallback.latest}
	gh := newGitHub()

	repos, err := gh.repositories()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: repositories: %v (using fallback)\n", err)
		t.Live = false
	}

	if len(repos) > 0 {
		t.Repos = len(repos)
		sorted := append([]repo(nil), repos...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].PushedAt.After(sorted[j].PushedAt) })
		for _, r := range sorted {
			if r.Name == profileRepo {
				continue
			}
			t.Latest = truncate(r.Name, 22)
			break
		}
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

// palette is GitHub's own colour set. The banner is painted in the same surfaces, borders and
// text tones the page uses, so switching the theme swaps one image for its twin with no seam.
type palette struct {
	name    string
	bg      string
	border  string
	text    string
	muted   string
	accent  string
	success string
}

var (
	dark = palette{
		name:    "dark",
		bg:      "#0d1117",
		border:  "#30363d",
		text:    "#e6edf3",
		muted:   "#8b949e",
		accent:  "#58a6ff",
		success: "#3fb950",
	}
	light = palette{
		name:    "light",
		bg:      "#f6f8fa",
		border:  "#d0d7de",
		text:    "#1f2328",
		muted:   "#656d76",
		accent:  "#0969da",
		success: "#1a7f37",
	}
)

// langColors follows GitHub's own language dots, so the bar matches the colour a visitor
// already sees on the repository cards. Unknown languages fall back to the muted tone.
var langColors = map[string]string{
	"Go":         "#00ADD8",
	"TypeScript": "#3178c6",
	"JavaScript": "#f1e05a",
	"HTML":       "#e34c26",
	"SCSS":       "#c6538c",
	"CSS":        "#563d7c",
	"C#":         "#178600",
	"Python":     "#3572A5",
	"Java":       "#b07219",
	"Shell":      "#89e051",
	"Dockerfile": "#384d54",
	"Vue":        "#41b883",
}

func langColor(name string, p palette) string {
	if c, ok := langColors[name]; ok {
		return c
	}
	return p.muted
}

// ---------------------------------------------------------------- hero banner

const (
	heroW = 840
	heroH = 185

	padX   = 32
	rightX = heroW - padX

	nameY  = 52
	roleY  = 78
	whereY = 100

	ruleY   = 116
	barY    = 128
	barH    = 8
	legendY = 162

	badgeW = 168
	badgeH = 30
	badgeY = 26

	nameText  = "Alvaro Rivera"
	roleText  = "Full-Stack &amp; Backend Developer · .NET 8 · Go · Angular · Docker"
	whereText = "Cochabamba, Bolivia (Remote LATAM / Hybrid)"
	badgeText = "Open to work"
)

// fontAttr uses the system UI stack: an SVG served as an image cannot load webfonts.
const fontAttr = `font-family="-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif"`

func renderHero(p palette, t telemetry) string {
	styles := []string{
		fmt.Sprintf(".card  { fill: %s; stroke: %s; stroke-width: 1; }", p.bg, p.border),
		fmt.Sprintf(".name  { fill: %s; font-size: 30px; font-weight: 700; letter-spacing: -0.6px; }", p.text),
		fmt.Sprintf(".role  { fill: %s; font-size: 15px; }", p.accent),
		fmt.Sprintf(".where { fill: %s; font-size: 13px; }", p.muted),
		fmt.Sprintf(".small { fill: %s; font-size: 12.5px; }", p.muted),
		fmt.Sprintf(".pill  { fill: %s; stroke: %s; }", p.bg, p.border),
		fmt.Sprintf(".open  { fill: %s; font-size: 12.5px; font-weight: 600; }", p.success),
		fmt.Sprintf(".dot   { fill: %s; animation: pulse 2.6s ease-in-out infinite; }", p.success),
		fmt.Sprintf(".halo  { fill: %s; opacity: .28; }", p.success),
		fmt.Sprintf(".rule  { stroke: %s; stroke-width: 1; }", p.border),
		"@keyframes pulse { 0%, 100% { opacity: 1; } 50% { opacity: .3; } }",
		"@media (prefers-reduced-motion: reduce) { .dot { animation: none; } }",
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d"`, heroW, heroH, heroW, heroH)
	b.WriteString("\n     role=\"img\" aria-labelledby=\"ttl dsc\"\n     " + fontAttr + ">\n")
	b.WriteString("  <title id=\"ttl\">Alvaro Rivera — full-stack and backend developer</title>\n")
	b.WriteString("  <desc id=\"dsc\">Profile banner: name, role, location and availability, followed by the real language distribution of the public repositories and the latest project.</desc>\n")
	b.WriteString("  <style>\n    " + strings.Join(styles, "\n    ") + "\n  </style>\n\n")

	fmt.Fprintf(&b, "  <rect class=\"card\" x=\"0.5\" y=\"0.5\" width=\"%d\" height=\"%d\" rx=\"12\"/>\n\n", heroW-1, heroH-1)

	fmt.Fprintf(&b, "  <text class=\"name\" x=\"%d\" y=\"%d\">%s</text>\n", padX, nameY, nameText)
	fmt.Fprintf(&b, "  <text class=\"role\" x=\"%d\" y=\"%d\">%s</text>\n", padX, roleY, roleText)
	fmt.Fprintf(&b, "  <text class=\"where\" x=\"%d\" y=\"%d\">%s</text>\n\n", padX, whereY, whereText)

	pillX, midY := rightX-badgeW, badgeY+badgeH/2
	b.WriteString("  <g>\n")
	fmt.Fprintf(&b, "    <rect class=\"pill\" x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" rx=\"%d\"/>\n", pillX, badgeY, badgeW, badgeH, badgeH/2)
	fmt.Fprintf(&b, "    <circle class=\"halo\" cx=\"%d\" cy=\"%d\" r=\"7\"/>\n", pillX+19, midY)
	fmt.Fprintf(&b, "    <circle class=\"dot\" cx=\"%d\" cy=\"%d\" r=\"3.5\"/>\n", pillX+19, midY)
	fmt.Fprintf(&b, "    <text class=\"open\" x=\"%d\" y=\"%.1f\">%s</text>\n", pillX+33, float64(midY)+4.5, badgeText)
	b.WriteString("  </g>\n\n")

	fmt.Fprintf(&b, "  <line class=\"rule\" x1=\"%d\" y1=\"%d\" x2=\"%d\" y2=\"%d\"/>\n", padX, ruleY, rightX, ruleY)

	b.WriteString(languageBar(p, t.Langs))
	b.WriteString(legend(p, t.Langs))
	b.WriteString(meta(t))
	b.WriteString("</svg>\n")
	return b.String()
}

func languageBar(p palette, langs []language) string {
	var b strings.Builder

	barW := float64(rightX - padX)
	const gap = 2.0
	usable := barW - gap*float64(max(0, len(langs)-1))

	fmt.Fprintf(&b, "  <clipPath id=\"bar\"><rect x=\"%d\" y=\"%d\" width=\"%.0f\" height=\"%d\" rx=\"4\"/></clipPath>\n",
		padX, barY, barW, barH)
	b.WriteString("  <g clip-path=\"url(#bar)\">\n")
	fmt.Fprintf(&b, "    <rect x=\"%d\" y=\"%d\" width=\"%.0f\" height=\"%d\" fill=\"%s\" opacity=\".45\"/>\n",
		padX, barY, barW, barH, p.border)

	x := float64(padX)
	for i, l := range langs {
		w := l.Share * usable
		if i == len(langs)-1 {
			w = float64(rightX) - x // absorb rounding so the bar closes flush
		}
		fmt.Fprintf(&b, "    <rect x=\"%.2f\" y=\"%d\" width=\"%.2f\" height=\"%d\" fill=\"%s\"/>\n",
			x, barY, w, barH, langColor(l.Name, p))
		x += w + gap
	}
	b.WriteString("  </g>\n\n")
	return b.String()
}

// textWidth approximates the advance of the UI sans stack at 12.5px. It only places the
// legend dots and the gap to the right-hand status line, so a per-class table is enough.
func textWidth(s string) float64 {
	total := 0.0
	for _, r := range s {
		switch {
		case r == ' ':
			total += 3.6
		case r == '.' || r == ',' || r == ':' || r == '-':
			total += 3.8
		case r == '%':
			total += 9.6
		case r >= 'a' && r <= 'z':
			total += 6.7
		case r >= 'A' && r <= 'Z':
			total += 8.2
		case r >= '0' && r <= '9':
			total += 7.1
		default:
			total += 6.5
		}
	}
	return total
}

func legend(p palette, langs []language) string {
	var b strings.Builder
	x := float64(padX)
	for _, l := range langs {
		label := fmt.Sprintf("%s %d%%", l.Name, l.Pct)
		fmt.Fprintf(&b, "  <circle cx=\"%.1f\" cy=\"%d\" r=\"3.2\" fill=\"%s\"/>\n",
			x+3.2, legendY-4, langColor(l.Name, p))
		fmt.Fprintf(&b, "  <text class=\"small\" x=\"%.1f\" y=\"%d\">%s</text>\n",
			x+11, legendY, html.EscapeString(label))
		x += 11 + textWidth(label) + 20
	}
	return b.String()
}

func meta(t telemetry) string {
	line := fmt.Sprintf("%d repos · latest %s", t.Repos, t.Latest)
	return fmt.Sprintf("  <text class=\"small\" x=\"%d\" y=\"%d\" text-anchor=\"end\">%s</text>\n\n",
		rightX, legendY, html.EscapeString(line))
}

// ---------------------------------------------------------------- project icons

// projectIcon is a 16x16 stroke glyph reused in both themes: one neutral gray (GitHub's
// own) stays legible on #0d1117 and on #f6f8fa, so the README needs no <picture> per icon.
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

// iconStroke is GitHub's mid gray: 4.1:1 on #0d1117 and 3.6:1 on #f6f8fa, enough for a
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

	if err := writeFile("assets/hero-dark.svg", renderHero(dark, t)); err != nil {
		fatal(err)
	}
	if err := writeFile("assets/hero-light.svg", renderHero(light, t)); err != nil {
		fatal(err)
	}
	for _, g := range projectIcons {
		if err := writeFile("assets/"+g.file+".svg", renderIcon(g)); err != nil {
			fatal(err)
		}
	}

	mode := "live"
	if !t.Live {
		mode = "fallback"
	}
	parts := make([]string, 0, len(t.Langs))
	for _, l := range t.Langs {
		parts = append(parts, fmt.Sprintf("%s %d%%", l.Name, l.Pct))
	}
	fmt.Printf("assets/hero-{dark,light}.svg written (%s)\n", mode)
	fmt.Printf("  repos: %d  latest: %s  synced: %s (UTC-4)\n", t.Repos, t.Latest, t.Date)
	fmt.Printf("  languages: %s\n", strings.Join(parts, " · "))
	fmt.Printf("assets/proj-*.svg written (%d icons)\n", len(projectIcons))
}

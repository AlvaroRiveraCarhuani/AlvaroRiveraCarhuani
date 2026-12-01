// Command gen renders every static panel of the profile README into assets/.
//
//	terminal-dark.svg / terminal-light.svg  — REST API: public non-fork repos, the most
//	                                          recently pushed repository, language bytes, date
//	activity-dark.svg / activity-light.svg  — GraphQL API: 52-week contribution calendar,
//	                                          current/longest streak, most active day
//	btn-{linkedin,email}-{dark,light}.svg   — static contact buttons
//
// Standard library only. Typical usage:
//
//	GITHUB_TOKEN=$(gh auth token) go run ./cmd/gen
//	PROFILE_TOKEN=ghp_xxx go run ./cmd/gen     # adds private contributions
//
// Without any token the banners still render: the terminal falls back to a fixed dataset and
// the activity panel is kept from a previous run, or rendered as an explicit offline state.
// PROFILE_TOKEN (or GITHUB_TOKEN) is read from the environment and never written anywhere.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	user      = "AlvaroRiveraCarhuani"
	apiBase   = "https://api.github.com"
	graphQL   = "https://api.github.com/graphql"
	userAgent = "AlvaroRiveraCarhuani-profile-banners"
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

// apiToken prefers PROFILE_TOKEN (a personal token that can see private contributions) and
// falls back to GITHUB_TOKEN (what GitHub Actions injects).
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

// ---------------------------------------------------------------- GitHub GraphQL

const contributionsQuery = `query ProfileCalendar($login: String!) {
  user(login: $login) {
    contributionsCollection {
      totalCommitContributions
      totalPullRequestContributions
      totalIssueContributions
      restrictedContributionsCount
      contributionCalendar {
        totalContributions
        weeks {
          contributionDays {
            date
            contributionCount
            weekday
          }
        }
      }
    }
  }
}`

type graphQLDay struct {
	Date              string `json:"date"`
	ContributionCount int    `json:"contributionCount"`
	Weekday           int    `json:"weekday"`
}

type graphQLWeek struct {
	ContributionDays []graphQLDay `json:"contributionDays"`
}

type graphQLPayload struct {
	Data struct {
		User struct {
			ContributionsCollection struct {
				TotalCommitContributions      int `json:"totalCommitContributions"`
				TotalPullRequestContributions int `json:"totalPullRequestContributions"`
				TotalIssueContributions       int `json:"totalIssueContributions"`
				RestrictedContributionsCount  int `json:"restrictedContributionsCount"`
				ContributionCalendar          struct {
					TotalContributions int           `json:"totalContributions"`
					Weeks              []graphQLWeek `json:"weeks"`
				} `json:"contributionCalendar"`
			} `json:"contributionsCollection"`
		} `json:"user"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// fetchActivity asks the GraphQL API for the contribution calendar of the last year.
func (g *github) fetchActivity() (activity, error) {
	if g.token == "" {
		return activity{}, fmt.Errorf("no PROFILE_TOKEN or GITHUB_TOKEN in the environment")
	}

	body, err := json.Marshal(map[string]any{
		"query":     contributionsQuery,
		"variables": map[string]string{"login": user},
	})
	if err != nil {
		return activity{}, err
	}

	req, err := http.NewRequest(http.MethodPost, graphQL, bytes.NewReader(body))
	if err != nil {
		return activity{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "bearer "+g.token)

	res, err := g.http.Do(req)
	if err != nil {
		return activity{}, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return activity{}, fmt.Errorf("graphql: HTTP %d", res.StatusCode)
	}

	var payload graphQLPayload
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return activity{}, err
	}
	if len(payload.Errors) > 0 {
		return activity{}, fmt.Errorf("graphql: %s", payload.Errors[0].Message)
	}

	c := payload.Data.User.ContributionsCollection
	if len(c.ContributionCalendar.Weeks) == 0 {
		return activity{}, fmt.Errorf("graphql: empty contribution calendar")
	}

	a := activity{
		Total:      c.ContributionCalendar.TotalContributions,
		Commits:    c.TotalCommitContributions,
		PRs:        c.TotalPullRequestContributions,
		Issues:     c.TotalIssueContributions,
		Restricted: c.RestrictedContributionsCount,
		Live:       true,
	}
	for _, w := range c.ContributionCalendar.Weeks {
		week := make([]calDay, 0, len(w.ContributionDays))
		for _, d := range w.ContributionDays {
			week = append(week, calDay{Date: d.Date, Count: d.ContributionCount})
		}
		a.Weeks = append(a.Weeks, week)
	}
	a.summarize()
	return a, nil
}

// ---------------------------------------------------------------- terminal telemetry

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

// ---------------------------------------------------------------- contribution data

type calDay struct {
	Date  string
	Count int
}

type activity struct {
	Total         int
	Commits       int
	PRs           int
	Issues        int
	Restricted    int
	Weeks         [][]calDay // 52 columns, 7 days each, oldest first
	CurrentStreak int
	LongestStreak int
	BestDay       calDay
	Live          bool
}

// summarize derives the streaks, the most active day and trims the calendar to 52 weeks.
func (a *activity) summarize() {
	if len(a.Weeks) > 52 {
		a.Weeks = a.Weeks[len(a.Weeks)-52:]
	}

	days := make([]calDay, 0, len(a.Weeks)*7)
	for _, w := range a.Weeks {
		days = append(days, w...)
	}
	if len(days) == 0 {
		return
	}

	run, longest := 0, 0
	best := days[0]
	for _, d := range days {
		if d.Count > 0 {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
		if d.Count > best.Count {
			best = d
		}
	}
	a.LongestStreak = longest
	a.BestDay = best

	// The current streak runs up to today; an empty today does not break yesterday's streak.
	end := len(days) - 1
	if days[end].Count == 0 && end > 0 && days[end-1].Count > 0 {
		end--
	}
	cur := 0
	for i := end; i >= 0 && days[i].Count > 0; i-- {
		cur++
	}
	a.CurrentStreak = cur
}

// synthetic builds a 52-week calendar without the API: either an honest empty grid or, with
// counts, a deterministic fixture used to inspect the layout of the heat map.
func synthetic(counts bool) activity {
	today := time.Now().In(time.FixedZone("UTC-4", -4*60*60))
	weekday := int(today.Weekday())

	a := activity{}
	for w := 0; w < 52; w++ {
		week := make([]calDay, 0, 7)
		for d := 0; d < 7; d++ {
			offset := (w-51)*7 + (d - weekday)
			date := today.AddDate(0, 0, offset).Format("2006-01-02")
			count := 0
			if counts {
				// Deterministic pseudo-pattern: quiet weekends, busier mid-week.
				if (w*7+d)%9 != 0 {
					count = ((w*7 + d*3) % 11)
					if d == 0 || d == 6 {
						count /= 3
					}
				}
			}
			week = append(week, calDay{Date: date, Count: count})
		}
		a.Weeks = append(a.Weeks, week)
	}

	if counts {
		a.Live = true // numbers exist, so the card renders values instead of the offline state
		for _, w := range a.Weeks {
			for _, d := range w {
				a.Total += d.Count
				a.Commits += d.Count
			}
		}
		a.PRs = a.Total / 12
		a.Commits -= a.PRs
	}
	a.summarize()
	return a
}

// ---------------------------------------------------------------- palettes

type palette struct {
	name                          string
	bg, border, rule, text, muted string
	key, prompt, highlight        string
	series                        [5]string
	heat                          [5]string // contribution levels 0..4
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
	heat:      [5]string{"#313244", "#4e5e5b", "#6b8a72", "#89b789", "#a6e3a1"},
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
	heat:      [5]string{"#ccd0da", "#a9c4ae", "#86b882", "#63ac56", "#40a02b"},
}

const fontStack = "font-family=\"'JetBrains Mono', 'Fira Code', ui-monospace, SFMono-Regular, Menlo, monospace\""

// ---------------------------------------------------------------- terminal cards

// Terminal layout (viewBox units).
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

func renderTerminal(p palette, t telemetry) string {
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
	b.WriteString("\n     role=\"img\" aria-labelledby=\"ttl dsc\"\n     " + fontStack + ">\n")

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

func bottomPrompt() string {
	cursorX := float64(padX) + float64(len(promptText))*approxCharW + 2
	return "  <g class=\"line d8\">\n" +
		fmt.Sprintf("    <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan></text>\n",
			promptY, padX, promptText) +
		fmt.Sprintf("    <rect class=\"cursor\" x=\"%.1f\" y=\"%d\" width=\"8\" height=\"13\" rx=\"1\"/>\n", cursorX, promptY-11) +
		"  </g>\n"
}

// ---------------------------------------------------------------- activity card

// Activity layout (viewBox units).
const (
	actW = 840
	actH = 195

	actPromptY = 27
	gridTop    = 52
	gridLeft   = 28
	cellSize   = 13
	cellStep   = 15
	actLegendY = 176

	activityCmd = `git log --stat --since="1 year ago"`
)

func heatLevel(count int) int {
	switch {
	case count <= 0:
		return 0
	case count <= 2:
		return 1
	case count <= 5:
		return 2
	case count <= 9:
		return 3
	default:
		return 4
	}
}

func commas(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	if pre := len(s) % 3; pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := len(s) % 3; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func renderActivity(p palette, a activity) string {
	var b strings.Builder

	style := fmt.Sprintf(`
    .card   { fill: %s; stroke: %s; stroke-width: 1.5; }
    .txt    { fill: %s; font-size: 12.5px; }
    .muted  { fill: %s; font-size: 11.5px; }
    .prompt { fill: %s; }
    .stat   { fill: %s; }
    .cell   { rx: 2; }
    .rise   { animation: fade .6s ease-out backwards; }
    @keyframes fade { from { opacity: 0; } }
    @media (prefers-reduced-motion: reduce) { .rise { animation: none; } }
`, p.bg, p.border, p.text, p.muted, p.prompt, p.highlight)

	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 840 195" width="840" height="195"`)
	b.WriteString("\n     role=\"img\" aria-labelledby=\"ttl dsc\"\n     " + fontStack + ">\n")
	b.WriteString("  <title id=\"ttl\">Contribution activity — Alvaro Regulo Rivera Carhuani</title>\n")
	b.WriteString("  <desc id=\"dsc\">Contribution heat map of the last 52 weeks with the yearly total, ")
	b.WriteString("longest streak and current streak.</desc>\n")
	b.WriteString("  <style>" + style + "  </style>\n\n")

	b.WriteString(fmt.Sprintf("  <rect class=\"card\" x=\"1\" y=\"1\" width=\"%d\" height=\"%d\" rx=\"12\"/>\n\n",
		actW-2, actH-2))

	// Header: command on the left, yearly summary on the right.
	b.WriteString(fmt.Sprintf("  <text class=\"txt\" y=\"%d\"><tspan x=\"%d\" class=\"prompt\" xml:space=\"preserve\">%s</tspan><tspan>%s</tspan></text>\n",
		actPromptY, padX, promptText, html.EscapeString(activityCmd)))
	b.WriteString(fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\" text-anchor=\"end\">", actPromptY, actW-padX))
	if a.Live {
		b.WriteString(fmt.Sprintf(`<tspan xml:space="preserve">total </tspan><tspan class="stat">%s</tspan>`, commas(a.Total)))
		b.WriteString(`<tspan xml:space="preserve"> · </tspan>`)
		b.WriteString(fmt.Sprintf(`<tspan xml:space="preserve">longest </tspan><tspan class="stat">%dd</tspan>`, a.LongestStreak))
		b.WriteString(`<tspan xml:space="preserve"> · </tspan>`)
		b.WriteString(fmt.Sprintf(`<tspan xml:space="preserve">current </tspan><tspan class="stat">%dd</tspan>`, a.CurrentStreak))
	} else {
		b.WriteString("total — · longest — · current —")
	}
	b.WriteString("</text>\n\n")

	// 52 weeks x 7 days.
	b.WriteString("  <g class=\"rise\">\n")
	for w, week := range a.Weeks {
		for d, day := range week {
			if d > 6 {
				break
			}
			b.WriteString(fmt.Sprintf("    <rect class=\"cell\" x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" fill=\"%s\"/>\n",
				gridLeft+w*cellStep, gridTop+d*cellStep, cellSize, cellSize, p.heat[heatLevel(day.Count)]))
		}
	}
	b.WriteString("  </g>\n\n")

	// Legend on the left, commits / PR split on the right.
	legendX := padX + 40
	b.WriteString(fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\">Less</text>\n", actLegendY, padX))
	for i := 0; i < 5; i++ {
		b.WriteString(fmt.Sprintf("  <rect class=\"cell\" x=\"%d\" y=\"%d\" width=\"11\" height=\"11\" rx=\"2\" fill=\"%s\"/>\n",
			legendX+i*15, actLegendY-10, p.heat[i]))
	}
	b.WriteString(fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\">More</text>\n", actLegendY, legendX+5*15+6))

	b.WriteString(fmt.Sprintf("  <text class=\"muted\" y=\"%d\" x=\"%d\" text-anchor=\"end\">", actLegendY, actW-padX))
	if a.Live {
		b.WriteString(fmt.Sprintf(`<tspan xml:space="preserve">commits </tspan><tspan class="stat">%s</tspan>`, commas(a.Commits)))
		b.WriteString(`<tspan xml:space="preserve"> / PRs </tspan>`)
		b.WriteString(fmt.Sprintf(`<tspan class="stat">%s</tspan>`, commas(a.PRs)))
	} else {
		b.WriteString("offline · awaiting token")
	}
	b.WriteString("</text>\n")

	b.WriteString("</svg>\n")
	return b.String()
}

// ---------------------------------------------------------------- contact buttons

type contactButton struct {
	file  string
	label string
	icon  string
}

const (
	iconLinkedIn = `<circle cx="2.6" cy="2.6" r="1.6" fill="{accent}"/>` +
		`<g stroke="{accent}" stroke-width="2.4" stroke-linecap="round" fill="none">` +
		`<path d="M2.6 6.2v6.4"/>` +
		`<path d="M7.4 12.6V9.2c0-1.7 1.2-2.9 2.9-2.9s2.9 1.2 2.9 2.9v3.4"/>` +
		`</g>`

	iconEmail = `<g stroke="{accent}" stroke-width="1.6" stroke-linejoin="round" fill="none">` +
		`<rect x="1" y="3.2" width="12" height="9" rx="1.6"/>` +
		`<path d="M1.7 4.4 7 8.6l5.3-4.2"/>` +
		`</g>`
)

func contactButtons() []contactButton {
	return []contactButton{
		{"btn-linkedin", "in/alvaro-riverac", iconLinkedIn},
		{"btn-email", "alvaro.regulo.rivera@gmail.com", iconEmail},
	}
}

func renderButton(p palette, b contactButton) string {
	const (
		fontSz   = 12.5
		charW    = 7.6
		padLeft  = 14.0
		padRight = 14.0
		iconSize = 14.0
		gapIcon  = 8.0
		height   = 32.0
	)
	width := padLeft + iconSize + gapIcon + float64(len(b.label))*charW + padRight
	textX := padLeft + iconSize + gapIcon
	iconY := (height - iconSize) / 2

	var s strings.Builder
	fmt.Fprintf(&s, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s"`,
		int(width+0.5), int(height), int(width+0.5), int(height), html.EscapeString(b.label))
	s.WriteString("\n     " + fontStack + ">\n")
	fmt.Fprintf(&s, "  <rect x=\"0.75\" y=\"0.75\" width=\"%.1f\" height=\"%.1f\" rx=\"6\" fill=\"%s\" stroke=\"%s\" stroke-width=\"1.5\"/>\n",
		width-1.5, height-1.5, p.bg, p.border)
	fmt.Fprintf(&s, "  <g transform=\"translate(%.1f %.1f)\">%s</g>\n", padLeft, iconY, strings.ReplaceAll(b.icon, "{accent}", p.key))
	fmt.Fprintf(&s, "  <text x=\"%.1f\" y=\"%.1f\" fill=\"%s\" font-size=\"%g\" xml:space=\"preserve\">%s</text>\n",
		textX, height/2+4.4, p.text, float64(fontSz), html.EscapeString(b.label))
	s.WriteString("</svg>\n")
	return s.String()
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

func exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

func main() {
	t := collect()

	if err := writeFile("assets/terminal-dark.svg", renderTerminal(mocha, t)); err != nil {
		fatal(err)
	}
	if err := writeFile("assets/terminal-light.svg", renderTerminal(latte, t)); err != nil {
		fatal(err)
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

	reportActivity()

	for _, b := range contactButtons() {
		if err := writeFile(fmt.Sprintf("assets/%s-dark.svg", b.file), renderButton(mocha, b)); err != nil {
			fatal(err)
		}
		if err := writeFile(fmt.Sprintf("assets/%s-light.svg", b.file), renderButton(latte, b)); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("assets/btn-{linkedin,email}-{dark,light}.svg written\n")
}

// reportActivity fetches the contribution calendar and writes the two activity cards.
func reportActivity() {
	gh := newGitHub()

	if os.Getenv("PROFILE_DEMO") != "" {
		a := synthetic(true)
		mustWriteActivity(a)
		fmt.Printf("assets/activity-{dark,light}.svg written (demo fixture: %d contributions)\n", a.Total)
		return
	}

	a, err := gh.fetchActivity()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: activity: %v\n", err)
		if exists("assets/activity-dark.svg") && exists("assets/activity-light.svg") {
			fmt.Println("assets/activity-{dark,light}.svg kept from the previous run")
			return
		}
		mustWriteActivity(synthetic(false))
		fmt.Println("assets/activity-{dark,light}.svg written (offline state)")
		return
	}

	mustWriteActivity(a)
	fmt.Printf("assets/activity-{dark,light}.svg written (live: %d contributions, longest %dd, current %dd, best %s)\n",
		a.Total, a.LongestStreak, a.CurrentStreak, a.BestDay.Date)
}

func mustWriteActivity(a activity) {
	if err := writeFile("assets/activity-dark.svg", renderActivity(mocha, a)); err != nil {
		fatal(err)
	}
	if err := writeFile("assets/activity-light.svg", renderActivity(latte, a)); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}

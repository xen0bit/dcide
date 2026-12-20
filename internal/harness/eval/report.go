package eval

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
)

func mdEscape(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}

// Markdown is the report as a Markdown document.
func (r Report) Markdown() string {
	var b strings.Builder
	title := r.Run
	if r.Record != nil {
		title = fmt.Sprintf("%s run of %s", r.Record.Domain, r.Record.Definition.Name)
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	if rec := r.Record; rec != nil {
		fmt.Fprintf(&b, "- Folder: `%s`\n- Model: %s\n- Domain: %s %s\n- Definition: %s@%s\n- Started: %s\n", r.Run, rec.Model, rec.Domain, rec.Version, rec.Definition.Name, short(rec.Definition.Hash), rec.Started)
	}
	t := r.Totals
	fmt.Fprintf(&b, "- Cases: %d, failed %d\n- Requests: %d, input tokens %d, cost $%.4f, model time %.1f s\n\n", t.Cases, t.Failed, t.Requests, t.Usage.Input, t.Usage.Cost.Total, t.Seconds)
	if r.Accuracy != nil {
		fmt.Fprintf(&b, "## Expected outcomes\n\n%d of %d cases right (%s).\n\n| Field | Right | Of |\n|---|---|---|\n", r.Matched, r.Scored, pct(*r.Accuracy))
		for _, p := range sortedFields(r.Fields) {
			f := r.Fields[p]
			fmt.Fprintf(&b, "| %s | %d | %d |\n", mdEscape(p), f.Right, f.All)
		}
		b.WriteString("\n")
	}
	if r.Judge != nil {
		fmt.Fprintf(&b, "## Against the labels\n\n```\n%s\n```\n\n", r.Judge.Text())
	}
	if c := r.Calibrated; c != nil {
		fmt.Fprintf(&b, "## Calibration\n\n%d probabilities: Brier %.3f, ECE %.3f, log loss %.3f. Best threshold %.1f, %s right.\n\n| Bin | N | Mean p | Frequency |\n|---|---|---|---|\n", c.N, c.Brier, c.ECE, c.LogLoss, c.Best.At, pct(c.Best.Accuracy))
		for _, bin := range c.Bins {
			if bin.N > 0 {
				fmt.Fprintf(&b, "| %.1f–%.1f | %d | %.2f | %.2f |\n", bin.From, bin.To, bin.N, bin.MeanP, bin.Frequency)
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("## Cases\n\n| Case | Ended | Steps | Requests | Cost | Expected | Outcome |\n|---|---|---|---|---|---|---|\n")
	for _, cs := range r.Cases {
		exp := ""
		if cs.Match != nil {
			if *cs.Match {
				exp = "right"
			} else {
				exp = "wrong: " + strings.Join(cs.Mismatches, ", ")
			}
		}
		ended := cs.Ended
		if cs.Failure != "" {
			ended += " (" + cs.Failure + ")"
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | $%.4f | %s | `%s` |\n", mdEscape(cs.Case), mdEscape(ended), cs.Steps, cs.Requests, cs.Cost, mdEscape(exp), mdEscape(clip(string(cs.Outcome), 200)))
	}
	return b.String()
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

var htmlPage = template.Must(template.New("report").Funcs(template.FuncMap{
	"pct":   pct,
	"short": short,
	"clip":  clip,
	"usd":   func(v float64) string { return fmt.Sprintf("$%.4f", v) },
	"f2":    func(v float64) string { return fmt.Sprintf("%.2f", v) },
	"f3":    func(v float64) string { return fmt.Sprintf("%.3f", v) },
	"join":  strings.Join,
	"width": func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) },
	"str":   func(b []byte) string { return string(b) },
	"deref": func(v any) any {
		switch x := v.(type) {
		case *float64:
			return *x
		case *bool:
			return *x
		}
		return v
	},
}).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>{{.Run}}</title>
<style>
body{font:15px/1.5 system-ui,sans-serif;margin:2rem auto;max-width:72rem;padding:0 1rem;color:#1d1d1f;background:#fff}
@media (prefers-color-scheme:dark){body{color:#e8e8ea;background:#16171a}th{background:#24262b!important}td,th{border-color:#33363c!important}}
table{border-collapse:collapse;width:100%;margin:1rem 0}td,th{border:1px solid #d8d8dc;padding:.35rem .55rem;text-align:left;vertical-align:top}
th{background:#f4f4f6}code{font-size:13px;word-break:break-all}.ok{color:#1f7a3f}.bad{color:#b3261e}
.bar{display:inline-block;height:.6rem;background:#4f6bed;border-radius:2px}
</style></head><body>
{{with .Record}}<h1>{{.Domain}} run of {{.Definition.Name}}</h1>
<p>Model <b>{{.Model}}</b> · {{.Domain}} {{.Version}} · definition {{.Definition.Name}}@{{short .Definition.Hash}} · started {{.Started}}</p>{{else}}<h1>{{.Run}}</h1>{{end}}
<p>{{.Totals.Cases}} cases, {{.Totals.Failed}} failed · {{.Totals.Requests}} requests · {{.Totals.Usage.Input}} input tokens · {{usd .Totals.Usage.Cost.Total}}</p>
{{if .Accuracy}}<h2>Expected outcomes</h2><p>{{.Matched}} of {{.Scored}} cases right ({{pct (deref .Accuracy)}}).</p>
<table><tr><th>Field</th><th>Right</th><th>Of</th></tr>{{$f := .Fields}}{{range $k, $v := .Fields}}<tr><td>{{$k}}</td><td>{{$v.Right}}</td><td>{{$v.All}}</td></tr>{{end}}</table>{{end}}
{{with .Judge}}<h2>Against the labels</h2><pre>{{.Text}}</pre>{{end}}
{{with .Calibrated}}<h2>Calibration</h2><p>{{.N}} probabilities · Brier {{f3 .Brier}} · ECE {{f3 .ECE}} · log loss {{f3 .LogLoss}} · best threshold {{.Best.At}} ({{pct .Best.Accuracy}} right)</p>
<table><tr><th>Bin</th><th>N</th><th>Mean p</th><th>Frequency</th></tr>{{range .Bins}}{{if .N}}<tr><td>{{f2 .From}}–{{f2 .To}}</td><td>{{.N}}</td><td><span class="bar" style="width:{{width .MeanP}}"></span> {{f2 .MeanP}}</td><td><span class="bar" style="width:{{width .Frequency}}"></span> {{f2 .Frequency}}</td></tr>{{end}}{{end}}</table>{{end}}
<h2>Cases</h2><table><tr><th>Case</th><th>Ended</th><th>Steps</th><th>Requests</th><th>Cost</th><th>Expected</th><th>Outcome</th></tr>
{{range .Cases}}<tr><td>{{.Case}}</td><td>{{.Ended}}{{if .Failure}} ({{.Failure}}){{end}}</td><td>{{.Steps}}</td><td>{{.Requests}}</td><td>{{usd .Cost}}</td><td>{{if .Match}}{{if deref .Match}}<span class="ok">right</span>{{else}}<span class="bad">wrong: {{join .Mismatches ", "}}</span>{{end}}{{end}}</td><td><code>{{clip (str .Outcome) 400}}</code></td></tr>{{end}}
</table></body></html>
`))

// HTML is the report as a page of its own, with no outside files.
func (r Report) HTML() (string, error) {
	var b bytes.Buffer
	err := htmlPage.Execute(&b, r)
	return b.String(), err
}

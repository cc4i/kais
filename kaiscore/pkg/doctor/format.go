package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// FormatReport renders a DoctorReport in table (default), json, or md format.
func FormatReport(w io.Writer, rep *engine.DoctorReport, format string) error {
	if rep == nil {
		rep = &engine.DoctorReport{}
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table":
		return renderDoctorTable(w, rep)
	case "json":
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	case "md", "markdown":
		return renderDoctorMarkdown(w, rep)
	default:
		return fmt.Errorf("unsupported output format %q (expected table, json, or md)", format)
	}
}

func renderDoctorTable(w io.Writer, rep *engine.DoctorReport) error {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "CHECK\tSTATUS\tSUMMARY\tHINT"); err != nil {
		return err
	}
	for _, c := range rep.Checks {
		hint := strings.TrimSpace(c.Hint)
		if hint == "" {
			hint = "-"
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Name, c.Status, c.Summary, hint); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func renderDoctorMarkdown(w io.Writer, rep *engine.DoctorReport) error {
	if _, err := fmt.Fprintln(w, "# kais doctor"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| Check | Status | Summary | Hint |"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| :--- | :--- | :--- | :--- |"); err != nil {
		return err
	}
	for _, c := range rep.Checks {
		hint := strings.TrimSpace(c.Hint)
		if hint == "" {
			hint = "-"
		}
		if _, err := fmt.Fprintf(w, "| %s | %s | %s | %s |\n",
			escapeMarkdownCell(c.Name),
			escapeMarkdownCell(string(c.Status)),
			escapeMarkdownCell(c.Summary),
			escapeMarkdownCell(hint),
		); err != nil {
			return err
		}
	}
	return nil
}

func escapeMarkdownCell(s string) string {
	out := strings.ReplaceAll(s, "|", `\|`)
	out = strings.ReplaceAll(out, "\r", " ")
	out = strings.ReplaceAll(out, "\n", " ")
	return strings.TrimSpace(out)
}

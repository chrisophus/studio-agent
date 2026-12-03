package report_test

import (
	"context"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/report"
)

func TestHiddenReportContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	for _, format := range report.Formats() {
		s := ctxprobe.Default()
		out, err := report.Render(ctx, s, format, []string{"pen", "pad"})
		if err != nil || out == "" {
			t.Errorf("Render(%s) = %q, %v", format, out, err)
		}
		s.Check(t, "report.Render "+format)
	}
	s := ctxprobe.Default()
	if v, err := report.Value(ctx, s, []string{"pen", "nib"}); err != nil || v != 150*40+20*5 {
		t.Errorf("Value = %d, %v", v, err)
	}
	s.Check(t, "report.Value")
}

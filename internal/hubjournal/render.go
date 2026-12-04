package hubjournal

import (
	"fmt"
	"strings"

	"github.com/daviddwlee84/lazylongarm/internal/ui/theme"
)

// Render uses local time and keeps the diagnostic markers visible without color.
func Render(e Entry, t theme.Theme, timeLayout string) string {
	levelStyle := t.Status(e.Level)
	if e.Level == "error" {
		levelStyle = t.Err
	}
	var marker string
	var style = t.Text
	switch {
	case strings.HasPrefix(e.Message, `msg="node online"`):
		marker, style = "UP", t.OK
	case strings.HasPrefix(e.Message, `msg="node offline"`):
		marker, style = "DOWN", t.Warn
	case strings.HasPrefix(e.Message, `msg="relay:`):
		marker, style = "RELAY", t.Accent
	}
	message := e.Message
	if marker != "" {
		message = style.Render("["+marker+"]") + " " + message
	}
	return t.Muted.Render(e.Time.Local().Format(timeLayout)) + " " +
		levelStyle.Render(fmt.Sprintf("%-5s", strings.ToUpper(e.Level))) + " " + message
}

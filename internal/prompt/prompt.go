package prompt

import (
	_ "embed"
	"strings"
	"text/template"
	"time"

	"github.com/leodnlv/family-bot/internal/store"
)

//go:embed system.md
var systemSource string

var systemTmpl = template.Must(template.New("system").Parse(systemSource))

const NoReply = "NO_REPLY"

func System(people []store.Person) (string, error) {
	var b strings.Builder
	err := systemTmpl.Execute(&b, struct{ People []store.Person }{people})
	return b.String(), err
}

type Envelope struct {
	From    string
	Topic   string
	At      time.Time
	ReplyTo string
	Text    string
	// Voice is the automatic transcript of a voice message; Text then holds its caption, if any.
	Voice string
}

func (e Envelope) String() string {
	var b strings.Builder
	b.WriteString("[from: " + e.From + " | topic: " + e.Topic + " | " + e.At.Format("Mon 2006-01-02 15:04") + " " + e.At.Location().String())
	if e.ReplyTo != "" {
		b.WriteString(" | reply_to: " + oneLine(e.ReplyTo, 200))
	}
	if e.Voice != "" {
		b.WriteString(" | voice, transcribed")
	}
	b.WriteString("]\n")
	if e.Voice == "" {
		b.WriteString(e.Text)
		return b.String()
	}
	b.WriteString(e.Voice)
	if e.Text != "" {
		b.WriteString("\n(caption: " + e.Text + ")")
	}
	return b.String()
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

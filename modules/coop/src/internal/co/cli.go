package co

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const help = `coop — messages and shared goals with another person's Kombinat

  status                           the connection service and your peers
  card                             your card: give it to the other person (human only)
  pair NAME CARD [--address HOST:PORT]   accept the other person's card (human only)
  address NAME HOST:PORT|none      where to connect to a peer (human only)
  allow NAME KEY VALUE             messages, their_agents, my_agents_read: on or off;
                                   goals: off, see or edit (human only)
  remove NAME                      cut a peer off at once and delete what was shared here (human only)

  send NAME TEXT...                send a message; - reads the text from stdin
  messages NAME [--before N]       the newest messages
  seen NAME N                      mark messages up to N as read (human only)
  goals NAME                       the shared goals
  goal-add NAME TITLE... [--owner me|them]
  goal-set NAME ID [--state open|doing|done|dropped] [--owner me|them|none] [--title TITLE]
  sync NAME                        connect now (human only)
  config                           the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 6 unreachable, 7 forbidden.
`

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, in io.Reader, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q, err := parse(args, in)
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	switch {
	case asJSON:
		_, _ = out.Write(doc)
	case err != nil:
		fmt.Fprintln(errOut, "coop:", err)
	case q.Op == "config":
		_, _ = out.Write(encode(data))
	default:
		show(out, q.Op, data)
	}
	return code
}

func parse(args []string, in io.Reader) (request, error) {
	q := request{Op: args[0]}
	flags := map[string][]string{"pair": {"address"}, "messages": {"before"}, "goal-add": {"owner"}, "goal-set": {"state", "owner", "title"}}[q.Op]
	got := map[string]string{}
	var words []string
next:
	for i := 1; i < len(args); i++ {
		for _, f := range flags {
			if args[i] == "--"+f {
				if i+1 == len(args) {
					return q, fail("invalid", "--%s needs a value", f)
				}
				got[f] = args[i+1]
				i++
				continue next
			}
		}
		words = append(words, args[i])
	}
	want, known := map[string]int{"status": 0, "config": 0, "card": 0, "pair": 2, "address": 2, "allow": 3, "remove": 1, "send": -2,
		"messages": 1, "seen": 2, "goals": 1, "goal-add": -2, "goal-set": 2, "sync": 1}[q.Op]
	switch {
	case !known:
		return q, fail("invalid", "unknown command %q; see help", args[0])
	case want >= 0 && len(words) != want:
		return q, fail("invalid", "%s takes %d argument(s); see help", q.Op, want)
	case want < 0 && len(words) < -want:
		return q, fail("invalid", "%s takes a name and a text; see help", q.Op)
	}
	if len(words) > 0 {
		q.Peer = words[0]
	}
	number := func(s string) (int64, error) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return 0, fail("invalid", "%q is no message number", s)
		}
		return n, nil
	}
	pick := func(name string) *string {
		if v, ok := got[name]; ok {
			if v == "none" && name == "owner" {
				v = ""
			}
			return &v
		}
		return nil
	}
	q.Title, q.State, q.Owner, q.Address = pick("title"), pick("state"), pick("owner"), pick("address")
	var err error
	if v, ok := got["before"]; ok {
		if q.Before, err = number(v); err != nil {
			return q, err
		}
	}
	switch q.Op {
	case "pair":
		q.Card = words[1]
	case "address":
		if words[1] == "none" {
			words[1] = ""
		}
		q.Address = &words[1]
	case "allow":
		q.Key, q.Value = words[1], words[2]
	case "seen":
		q.N, err = number(words[1])
	case "goal-set":
		q.Goal = words[1]
	case "goal-add":
		title := strings.Join(words[1:], " ")
		q.Title = &title
	case "send":
		q.Text = strings.Join(words[1:], " ")
		if q.Text == "-" {
			raw, rerr := io.ReadAll(io.LimitReader(in, 1<<20))
			q.Text, err = string(raw), rerr
		}
	}
	return q, err
}

func show(out io.Writer, op string, data any) {
	d, _ := data.(map[string]any)
	stamp := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
	who := func(mine bool, by string) string {
		return map[bool]string{true: "you", false: "they"}[mine] + map[bool]string{true: " (agent)"}[by != byHuman]
	}
	switch op {
	case "status":
		v := d["service"].(Service)
		switch {
		case !v.Running:
			fmt.Fprintln(out, "connection service: not running; it needs the grant coop:worker and a running core")
		case v.Problem != "":
			fmt.Fprintln(out, "connection service: running, but the port is not open:", v.Problem)
		case v.Listen != "":
			fmt.Fprintln(out, "connection service: running, listening on", v.Listen)
		default:
			fmt.Fprintln(out, "connection service: running, not listening")
		}
		for _, p := range d["peers"].([]view) {
			state := "never connected"
			if p.Contact != nil {
				state = "last contact " + stamp(*p.Contact)
			}
			if p.Problem != "" {
				state += "; " + problems[p.Problem]
			}
			fmt.Fprintf(out, "%-20s unread %d, waiting to be sent %d, open goals %d; %s\n", p.Name, p.Unread, p.Waiting, p.Goals, state)
		}
	case "card":
		fmt.Fprintf(out, "%s\n\nYour fingerprint: %s\nCompare it with the other person by voice.\n", d["card"], groups(d["fingerprint"].(string)))
	case "pair":
		v := d["peer"].(view)
		fmt.Fprintf(out, "Paired: %s\nTheir fingerprint: %s\nYour fingerprint:  %s\nCompare both by voice before you write. They must enter your card too.\n", v.Name, groups(v.Fingerprint), groups(d["own_fingerprint"].(string)))
	case "messages":
		for _, m := range d["messages"].([]Message) {
			fmt.Fprintf(out, "%d  %s  %s  %s %s\n    %s\n", m.N, stamp(m.At), who(m.Mine, m.By), m.State, m.Why, strings.ReplaceAll(m.Text, "\n", "\n    "))
		}
		if d["more"] == true {
			fmt.Fprintln(out, "older messages: --before N")
		}
	case "goals":
		for _, g := range d["goals"].([]Goal) {
			plus := ""
			if g.Seq > 0 {
				plus = "  (waits to be sent)"
			} else if g.Why != "" {
				plus = "  (not taken by them: " + g.Why + ")"
			}
			fmt.Fprintf(out, "%s  %-7s  %-4s  %s%s\n", g.ID, g.State, g.Owner, g.Title, plus)
		}
	default:
		_, _ = out.Write(encode(data))
	}
}

// groups makes a fingerprint readable aloud.
func groups(fp string) string {
	var parts []string
	for i := 0; i+4 <= len(fp); i += 4 {
		parts = append(parts, fp[i:i+4])
	}
	return strings.Join(parts, " ")
}

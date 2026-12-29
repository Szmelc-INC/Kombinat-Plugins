package as

import (
	"slices"
	"strings"
)

// A remote actor carries sentences that come from outside this computer, and takes the answers there. What the
// model may read for it is a list of its own, and it knows its own conversations only.

// stateNames are the parts of the state that remote.state can name.
var stateNames = []string{"agents", "conversations", "jobs", "limits", "mentioned", "proposals", "requests", "schedule", "tasks", "workflows"}

// withheld is what a remote sentence never gets of a row: free text that may repeat a prompt, an answer or a
// report. A job's title is often the start of its prompt, and a request's title repeats it.
var withheld = map[string][]string{
	"jobs":           {"title", "error"},
	"requests":       {"title"},
	"proposals":      {"summary"},
	"schedule_slots": {"reason"},
	"workflows":      {"error"},
}

// remote reports whether x is answered with the short lists: it was asked so, or by an actor that is remote now.
func (c *Config) remote(x *Turn) bool { return x.Remote || slices.Contains(c.Remote.Actors, x.By) }

// sees reports whether the state for this desk's sentence may hold the part called name.
func (d *desk) sees(name string) bool {
	return !d.remote || slices.Contains(d.cfg.Remote.State, name)
}

// withhold takes the free texts out of a remote sentence's state.
func (f *facts) withhold() {
	for _, s := range f.lists {
		for _, r := range s.items {
			for _, k := range withheld[s.name] {
				delete(r, k)
			}
		}
	}
}

// owns reports whether the caller may touch the conversation: a remote actor only those that carry its name, as
// discord:CHANNEL does for module:discord.
func (c *Config) owns(name string) bool {
	a := actor()
	return !slices.Contains(c.Remote.Actors, a) || strings.HasPrefix(name, strings.TrimPrefix(a, "module:")+":")
}

// asked reports whether the caller may see x of a conversation it owns: a remote actor only what it asked itself,
// for the human may have gone on in the panel, where the answer knows more.
func (c *Config) asked(x *Turn) bool {
	a := actor()
	return !slices.Contains(c.Remote.Actors, a) || x.By == a
}

// own refuses a remote actor everything outside its own conversations.
func (s Store) own(c *Config, q request) error {
	if !slices.Contains(c.Remote.Actors, actor()) {
		return nil
	}
	no := fail("forbidden", "%s may use its own conversations only (remote.actors)", actor())
	switch q.Op {
	case "say", "history", "forget":
		if !c.owns(q.Conversation) {
			return no
		}
	case "turn", "confirm", "reject":
		id := q.Turn
		if q.Op != "turn" {
			id = q.Action
		}
		k, err := keyOf(id)
		if err != nil {
			return err
		}
		t, err := s.load(k)
		if err != nil {
			return err
		}
		x := t.turn(id)
		if q.Op != "turn" {
			x, _ = t.action(id)
		}
		if x != nil && (!c.owns(t.Name) || !c.asked(x)) {
			return no
		}
	}
	return nil
}

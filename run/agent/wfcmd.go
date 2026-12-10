package agent

import (
	"strconv"
	"strings"
)

// command is a workflow command printed on stdout:
// ::name key=value,key=value::message
type command struct {
	name  string
	props map[string]string
	msg   string
}

// parseCommand reads a `::name ...::msg` line.
func parseCommand(line string) (command, bool) {
	if !strings.HasPrefix(line, "::") {
		return command{}, false
	}
	rest := line[2:]
	end := strings.Index(rest, "::")
	if end < 0 {
		return command{}, false
	}
	head, msg := rest[:end], rest[end+2:]
	name, props, _ := strings.Cut(head, " ")
	c := command{name: name, props: map[string]string{}, msg: unescapeData(msg)}
	if props != "" {
		for _, kv := range strings.Split(props, ",") {
			k, v, _ := strings.Cut(kv, "=")
			c.props[strings.TrimSpace(k)] = unescapeProp(v)
		}
	}
	return c, name != ""
}

func unescapeData(s string) string {
	return strings.NewReplacer("%0D", "\r", "%0A", "\n", "%25", "%").Replace(s)
}

func unescapeProp(s string) string {
	return strings.NewReplacer("%0D", "\r", "%0A", "\n", "%3A", ":", "%2C", ",", "%25", "%").Replace(s)
}

// commandHandler acts on one command for the step being run.
type commandHandler func(r *stepRun, c command)

// commands is the workflow command registry (add a command: add an entry).
var commands = map[string]commandHandler{
	"add-mask": func(r *stepRun, c command) { r.masker.Add(c.msg) },
	"error":    annotation("error"),
	"warning":  annotation("warning"),
	"notice":   annotation("notice"),
	"debug":    func(*stepRun, command) {},
	"group":    func(r *stepRun, c command) { r.log("stdout", "▸ "+c.msg) },
	"endgroup": func(*stepRun, command) {},
	"stop-commands": func(r *stepRun, c command) {
		r.stopToken = c.msg
	},
}

func annotation(level string) commandHandler {
	return func(r *stepRun, c command) {
		line, _ := strconv.Atoi(c.props["line"])
		r.send(Event{Type: EvAnnot, Level: level, Text: r.masker.Apply(c.msg), File: c.props["file"], Line: line})
	}
}

// handleLine runs a workflow command; it reports false for a plain line.
func (r *stepRun) handleLine(line string) bool {
	if r.stopToken != "" {
		if line == "::"+r.stopToken+"::" {
			r.stopToken = ""
			return true
		}
		return false
	}
	c, ok := parseCommand(line)
	if !ok {
		return false
	}
	h, known := commands[c.name]
	if !known {
		return false
	}
	h(r, c)
	return true
}

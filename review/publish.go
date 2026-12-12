package review

import (
	"path"
	"regexp"
	"strings"
)

// Publishes reports whether a shell command pushes code with git or changes
// what is on GitHub with gh: git push, a gh subcommand of pr, issue, release,
// repo, gist, workflow, run, secret or variable that writes, or gh api with a
// method other than GET. It reads each simple command after its assignments
// and the programs that only start another (env, sudo, timeout and the
// like), git's options before its subcommand, gh's flags between its words,
// and the commands bash -c, sh -c, zsh -c and eval are given. A command it
// cannot split is read as text, erring toward a push. A script the command
// runs that pushes is not seen here.
func Publishes(command string) bool {
	script, ok := splitWords(command)
	if !ok {
		return publishesText(command)
	}
	for _, simple := range script.commands {
		if publishesWords(simple) {
			return true
		}
	}
	return false
}

// launchers run the words after them as a command, after options of their
// own.
var launchers = map[string]bool{
	"command": true, "env": true, "exec": true, "nice": true, "nohup": true,
	"setsid": true, "sudo": true, "time": true, "timeout": true, "xargs": true,
}

func publishesWords(words []word) bool {
	words, _ = lead(words)
	for len(words) > 0 && launchers[path.Base(words[0].text)] {
		words = words[1:]
		for len(words) > 0 && (strings.HasPrefix(words[0].text, "-") || isAssignment(words[0].text) || sleepTime.MatchString(words[0].text)) {
			words = words[1:]
		}
	}
	if len(words) == 0 {
		return false
	}
	args := words[1:]
	switch path.Base(words[0].text) {
	case "git":
		return gitPushes(args)
	case "gh":
		return ghWrites(args)
	case "bash", "sh", "zsh", "dash":
		for i, w := range args {
			if w.text == "-c" && i+1 < len(args) {
				return args[i+1].open || Publishes(args[i+1].text)
			}
		}
	case "eval":
		texts := make([]string, 0, len(args))
		for _, w := range args {
			if w.open {
				return true
			}
			texts = append(texts, w.text)
		}
		return Publishes(strings.Join(texts, " "))
	}
	return false
}

// gitValueOptions are git's options before its subcommand that take the
// next word as their value.
var gitValueOptions = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--exec-path": true, "--config-env": true, "--super-prefix": true,
}

// gitPushes reports whether git's arguments are a push: its subcommand,
// after its own options, is push, or bash expands it further.
func gitPushes(args []word) bool {
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w.open:
			return true
		case gitValueOptions[w.text]:
			i++
		case strings.HasPrefix(w.text, "-"):
		default:
			return w.text == "push"
		}
	}
	return false
}

// ghReads are the subcommands of each gh group that change nothing on
// GitHub; the others of these groups do.
var ghReads = map[string]map[string]bool{
	"pr":       {"view": true, "list": true, "status": true, "checks": true, "diff": true, "checkout": true},
	"issue":    {"view": true, "list": true, "status": true},
	"release":  {"view": true, "list": true, "download": true},
	"repo":     {"view": true, "list": true, "clone": true, "set-default": true},
	"gist":     {"view": true, "list": true, "clone": true},
	"workflow": {"view": true, "list": true},
	"run":      {"view": true, "list": true, "watch": true, "download": true},
	"secret":   {"list": true},
	"variable": {"list": true, "get": true},
}

// ghValueFlags are gh's flags that take the next word as their value.
var ghValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}

// ghWrites reports whether gh's arguments change something on GitHub.
func ghWrites(args []word) bool {
	var plain []word
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w.open:
			return true
		case ghValueFlags[w.text]:
			i++
		case strings.HasPrefix(w.text, "-"):
		default:
			plain = append(plain, w)
		}
		if len(plain) == 2 {
			break
		}
	}
	if len(plain) == 0 {
		return false
	}
	if plain[0].text == "api" {
		return ghAPIWrites(args)
	}
	reads, ok := ghReads[plain[0].text]
	if !ok || len(plain) < 2 {
		return false
	}
	return !reads[plain[1].text]
}

// ghAPIWrites reports whether a gh api call uses a method other than GET:
// the one -X or --method names, or POST when it sends fields or a body.
func ghAPIWrites(args []word) bool {
	method, sends := "", false
	for i := 0; i < len(args); i++ {
		text := args[i].text
		name, value, joined := strings.Cut(text, "=")
		switch {
		case name == "-X" || name == "--method":
			if !joined {
				if i+1 >= len(args) || args[i+1].open {
					return true
				}
				i++
				value = args[i].text
			}
			method = value
		case strings.HasPrefix(text, "-X") && len(text) > 2:
			method = text[2:]
		case name == "-f" || name == "-F" || name == "--field" || name == "--raw-field" || name == "--input" ||
			strings.HasPrefix(text, "-f") || strings.HasPrefix(text, "-F"):
			sends = true
		}
	}
	switch strings.ToUpper(method) {
	case "":
		return sends
	case "GET", "HEAD":
		return false
	default:
		return true
	}
}

// publishText finds a push or a GitHub write in a command split no further
// than its text, as in a command substitution.
var publishText = []*regexp.Regexp{
	regexp.MustCompile(`(^|[^\w.-])git(\s+[^\s;&|]+)*?\s+push\b`),
	regexp.MustCompile(`(^|[^\w.-])gh\s+([^\s;&|]+\s+)*?(pr|issue|release|repo|gist|workflow|run|secret|variable)\s+(create|merge|close|reopen|edit|comment|review|ready|lock|unlock|update-branch|revert|delete|develop|transfer|pin|unpin|upload|archive|unarchive|rename|fork|sync|enable|disable|rerun|cancel|set|remove|deploy-key)\b`),
	regexp.MustCompile(`(^|[^\w.-])gh\s+api\b[^;&|\n]*(\s-X\s*['"]?(POST|PUT|PATCH|DELETE)|--method[=\s]+['"]?(POST|PUT|PATCH|DELETE)|\s-[fF]\s|--field|--raw-field|--input)`),
}

func publishesText(command string) bool {
	for _, re := range publishText {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

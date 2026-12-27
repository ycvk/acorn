package review

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Publishes reports whether a shell command pushes code with git or changes
// what is on GitHub with gh or on GitLab with glab: git push, a subcommand
// that writes of a group ghReads names, a glab command glabReads does not
// name, or gh api and glab api with a method other than GET. It reads each
// simple command after its assignments and the programs that only start another
// (env, sudo, timeout and the like), git's options before its subcommand, the
// flags of gh and glab between their words, and the commands bash -c, sh -c,
// zsh -c and eval are given. A command it cannot split is read as text, erring
// toward a push. A script the command runs that pushes is not seen here.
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
		return forgeWrites(args, ghReads, false)
	case "glab":
		return forgeWrites(args, glabReads, true)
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
var ghReads = map[string][]string{
	"pr":       {"view", "list", "status", "checks", "diff", "checkout"},
	"issue":    {"view", "list", "status"},
	"release":  {"view", "list", "download"},
	"repo":     {"view", "list", "clone", "set-default"},
	"gist":     {"view", "list", "clone"},
	"workflow": {"view", "list"},
	"run":      {"view", "list", "watch", "download"},
	"secret":   {"list"},
	"variable": {"list", "get"},
}

// glabReads are the same of glab, whose groups and subcommands go by other
// names too, and some of whose subcommands have their own. The empty
// subcommand stands for all of a group that changes nothing but this machine.
// Of the groups it leaves out, duo, minder, orbit and dependency-firewall hand
// their arguments to another program, and a name glab does not have may be the
// owner's alias for any command.
var glabReads = func() map[string][]string {
	reads := map[string][]string{
		"mr":                 {"view", "show", "list", "ls", "diff", "checkout", "issues", "issue", "approvers", "note list", "comment list"},
		"issue":              {"view", "show", "list", "ls", "note list", "comment list", "board view"},
		"incident":           {"view", "show", "list", "ls"},
		"work-items":         {"list", "ls"},
		"todo":               {"list", "ls"},
		"release":            {"view", "list", "ls", "download"},
		"repo":               {"view", "list", "ls", "clone", "search", "find", "lookup", "archive", "contributors", "users", "prune", "remote add"},
		"snippet":            {},
		"stack":              {"create", "new", "save", "amend", "delete", "list", "ls", "first", "last", "next", "prev", "move", "switch", "reorder", "infer"},
		"ci":                 {"view", "list", "ls", "get", "status", "stats", "trace", "lint", "config compile"},
		"schedule":           {"list", "ls"},
		"variable":           {"list", "ls", "get", "export", "ex"},
		"label":              {"list", "ls", "get"},
		"milestone":          {"list", "ls", "get"},
		"securefile":         {"list", "ls", "get", "show", "download"},
		"packages":           {"list", "ls", "download", "dl"},
		"container-registry": {"repository list", "repository ls", "repository view", "repository show", "tag list", "tag ls", "tag view", "tag show"},
		"deploy-key":         {"list", "ls", "get"},
		"deploy-token":       {"list", "ls", "get"},
		"ssh-key":            {"list", "ls", "get"},
		"gpg-key":            {"list", "ls", "get"},
		"token":              {"list", "ls"},
		"service-account":    {"list", "ls", "get", "token list", "token ls"},
		"runner":             {"list", "ls", "jobs", "managers"},
		"runner-controller":  {"list", "ls", "get", "scope list", "token list"},
		"cluster":            {"graph", "agent list", "agent ls", "agent check-manifest-usage", "agent check_manifest_usage", "agent token list", "agent token-cache list"},
		"security":           {"config status"},
		"opentofu":           {"state list", "state download"},
		"artifact-central":   {"status"},
		"job":                {"artifact"},
		"iteration":          {"list", "ls"},
		"timelog":            {"list", "ls"},
		"user":               {"events"},
		"search":             {"semantic"},
		"analytics":          {"query"},
		"attestation":        {"verify"},
		"changelog":          {"generate"},
		"alias":              {""},
		"auth":               {""},
		"check-update":       {""},
		"completion":         {""},
		"config":             {""},
		"help":               {""},
		"skills":             {""},
		"version":            {""},
		"whatsnew":           {""},
	}
	for name, group := range map[string]string{
		"project": "repo", "pipe": "ci", "pipeline": "ci", "sched": "schedule", "skd": "schedule",
		"var": "variable", "stacks": "stack", "cr": "container-registry", "rc": "runner-controller",
		"terraform": "opentofu", "tf": "opentofu", "ac": "artifact-central", "artifact-registry": "artifact-central", "v": "version",
	} {
		reads[name] = reads[group]
	}
	return reads
}()

// forgeValueFlags are the flags of gh and glab that take the next word as
// their value.
var forgeValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}

// forgeWrites reports whether the arguments of gh or glab, of whose groups
// reads are the subcommands that change nothing, change something on the
// forge; unnamed is what it reports of a group reads does not name.
func forgeWrites(args []word, reads map[string][]string, unnamed bool) bool {
	var plain []int
	for i := 0; i < len(args) && len(plain) < 2; i++ {
		w := args[i]
		switch {
		case w.open:
			return true
		case forgeValueFlags[w.text]:
			i++
		case strings.HasPrefix(w.text, "-"):
		default:
			plain = append(plain, i)
		}
	}
	if len(plain) == 0 {
		return false
	}
	group := args[plain[0]].text
	if group == "api" {
		return forgeAPIWrites(args)
	}
	readers, ok := reads[group]
	if !ok {
		return unnamed
	}
	if len(plain) < 2 {
		return false
	}
	given := args[plain[1]:]
	return !slices.ContainsFunc(readers, func(reader string) bool {
		names := strings.Fields(reader)
		return len(names) <= len(given) && slices.EqualFunc(names, given[:len(names)], func(name string, w word) bool {
			return name == w.text
		})
	})
}

// forgeAPIWrites reports whether a gh api or glab api call uses a method other
// than GET: the one -X or --method names, or POST when it sends fields or a
// body.
func forgeAPIWrites(args []word) bool {
	method, sends := "", false
	for i := 0; i < len(args); i++ {
		text := args[i].text
		// -i takes no value, so another short flag may follow it in one word.
		if strings.HasPrefix(text, "-i") {
			text = "-" + strings.TrimLeft(text[1:], "i")
		}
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
		case name == "-f" || name == "-F" || name == "--field" || name == "--raw-field" || name == "--input" || name == "--form" ||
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

// publishText finds a push or a write on a forge in a command split no further
// than its text, as in a command substitution.
var publishText = []*regexp.Regexp{
	regexp.MustCompile(`(^|[^\w.-])git(\s+[^\s;&|]+)*?\s+push\b`),
	regexp.MustCompile(`(^|[^\w.-])gh\s+([^\s;&|]+\s+)*?(pr|issue|release|repo|gist|workflow|run|secret|variable)\s+(create|merge|close|reopen|edit|comment|review|ready|lock|unlock|update-branch|revert|delete|develop|transfer|pin|unpin|upload|archive|unarchive|rename|fork|sync|enable|disable|rerun|cancel|set|remove|deploy-key)\b`),
	regexp.MustCompile(`(^|[^\w.-])glab\s+([^\s;&|]+\s+)*?(mr|issue|incident|work-items|todo|release|repo|project|snippet|stacks?|ci|pipe|pipeline|schedule|sched|skd|variable|var|label|milestone|securefile|packages|container-registry|cr|deploy-key|deploy-token|ssh-key|gpg-key|token|service-account|runner|runner-controller|rc|cluster(?:\s+agent)?|security|opentofu|terraform|tf|artifact-central|ac|artifact-registry)\s+([^\s;&|]+\s+)??(create|new|add|import|im|set|edit|update|overwrite|delete|del|remove|rm|merge|accept|close|resolve|reopen|open|note|comment|approve|revoke|unapprove|rebase|todo|add-todo|subscribe|sub|unsubscribe|unsub|done|upload|ul|transfer|fork|mirror|publish|run|run-trig|retry|trigger|cancel|sync|assign|unassign|rotate|rot|bootstrap|get-token|go-auth|login|clear|update-kubeconfig|enable|disable|lock|unlock|init)\b`),
	regexp.MustCompile(`(^|[^\w.-])glab\s+(duo|minder|orbit|dependency-firewall)\b`),
	// What is quoted may hold the &, ; and | that otherwise end the command.
	regexp.MustCompile(`(^|[^\w.-])(?:gh|glab)\s+([^\s;&|]+\s+)*?api\b("[^"]*"|'[^']*'|[^;&|\n])*?\s['"]?(-i*[fF]|(-i*X[\s=]*|--method[\s=]+)['"]?(\$|(?i:POST|PUT|PATCH|DELETE)\b)|--field\b|--raw-field\b|--input\b|--form\b)`),
}

func publishesText(command string) bool {
	command = strings.ReplaceAll(command, "\\\n", "")
	for _, re := range publishText {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

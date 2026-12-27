package review

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Publishes reports whether a shell command pushes code with git or changes
// what is on GitHub with gh or on GitLab with glab: git push, a gh or glab
// command ghReads or glabReads does not name, or gh api and glab api with a
// method other than GET. It reads each simple command after its assignments and
// the programs that only start another (env, sudo, timeout and the like) with
// the options of those, git's options before its subcommand, the flags of gh and
// glab between their words, and the commands find -exec, bash -c, sh -c, zsh -c
// and eval are given. A command it cannot split is read as text, erring toward
// a push, with every gh and glab command that starts in it held to the same
// lists. A script the command runs that pushes is not seen here.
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

// launcher is a program that runs the words after it as a command, after
// options of its own.
type launcher struct {
	// valued are the letters of the options that take a value, and long the
	// long options that take the next word as theirs.
	valued string
	long   []string
}

// launchers have the options of both the GNU and the BSD programs.
var launchers = map[string]launcher{
	"command": {},
	"env":     {valued: "aCPSu", long: []string{"--argv0", "--chdir", "--env0-from", "--split-string", "--unset"}},
	"exec":    {valued: "a"},
	"nice":    {valued: "n", long: []string{"--adjustment"}},
	"nohup":   {},
	"setsid":  {},
	"sudo": {valued: "CDghpRrTtUu", long: []string{
		"--chdir", "--chroot", "--close-from", "--command-timeout", "--group", "--host", "--other-user", "--prompt", "--role", "--type", "--user",
	}},
	"time":    {valued: "fo", long: []string{"--format", "--output"}},
	"timeout": {valued: "ks", long: []string{"--kill-after", "--signal"}},
	"xargs": {valued: "adEIJLnPRSs", long: []string{
		"--arg-file", "--delimiter", "--max-args", "--max-chars", "--max-procs", "--process-slot-var",
	}},
}

// takesNext reports whether text is an option whose value is the next word:
// letters after the first that takes a value are its value.
func (l launcher) takesNext(text string) bool {
	if strings.HasPrefix(text, "--") {
		return slices.Contains(l.long, text)
	}
	return strings.HasPrefix(text, "-") && strings.IndexAny(text, l.valued) == len(text)-1
}

func publishesWords(words []word) bool {
	words, _ = lead(words)
	// lead takes time off as the keyword it is, and leaves its one option.
	if len(words) > 0 && words[0].text == "-p" {
		words = words[1:]
	}
	for len(words) > 0 {
		l, ok := launchers[path.Base(words[0].text)]
		if !ok {
			break
		}
		words = words[1:]
		for len(words) > 0 && (strings.HasPrefix(words[0].text, "-") || isAssignment(words[0].text) || sleepTime.MatchString(words[0].text)) {
			if l.takesNext(words[0].text) && len(words) > 1 {
				words = words[1:]
			}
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
		return forgeWrites(args, ghReads)
	case "glab":
		return forgeWrites(args, glabReads)
	case "bash", "sh", "zsh", "dash":
		at := slices.IndexFunc(args, func(w word) bool { return shortOption(w.text, 'c') })
		// The command follows the options, of which -o and -O take a value.
		for i := at; i >= 0 && i < len(args); i++ {
			w := args[i]
			switch {
			case !strings.HasPrefix(w.text, "-") && !strings.HasPrefix(w.text, "+"):
				return w.open || Publishes(w.text)
			case strings.HasSuffix(w.text, "o") || strings.HasSuffix(w.text, "O"):
				i++
			}
		}
	case "find":
		for i, w := range args {
			if !slices.Contains(findRuns, w.text) {
				continue
			}
			run := args[i+1:]
			if end := slices.IndexFunc(run, func(w word) bool { return w.text == ";" || w.text == "+" }); end >= 0 {
				run = run[:end]
			}
			if publishesWords(run) {
				return true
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

// findRuns are the find expressions that run the words after them as a
// command, up to ; or +.
var findRuns = []string{"-exec", "-execdir", "-ok", "-okdir"}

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
// GitHub, by all the names they go by; some have subcommands of their own. The
// empty subcommand stands for all of a group that changes nothing but this
// machine. What it leaves out waits for the owner: copilot and extension exec
// hand their arguments to another program, codespace ssh, logs and ports start
// a codespace that is stopped, and a name gh does not have is an extension or
// the owner's alias for any command.
var ghReads = withNames(map[string][]string{
	"pr":          {"view", "list", "ls", "status", "checks", "diff", "checkout", "co"},
	"issue":       {"view", "list", "ls", "status", "artifact view", "artifact list", "artifact ls", "artifact download"},
	"release":     {"view", "list", "ls", "download", "verify", "verify-asset"},
	"repo":        {"view", "list", "ls", "clone", "set-default", "read-dir", "read-file", "autolink view", "autolink list", "autolink ls", "deploy-key list", "deploy-key ls", "gitignore", "license"},
	"gist":        {"view", "list", "ls", "clone"},
	"workflow":    {"view", "list", "ls"},
	"run":         {"view", "list", "ls", "watch", "download"},
	"secret":      {"list", "ls"},
	"variable":    {"list", "ls", "get"},
	"label":       {"list", "ls"},
	"cache":       {"list", "ls"},
	"project":     {"view", "list", "ls", "field-list", "item-list"},
	"discussion":  {"view", "list", "ls"},
	"ruleset":     {"view", "list", "ls", "check"},
	"codespace":   {"view", "list", "ls"},
	"agent-task":  {"view", "list"},
	"org":         {"list", "ls"},
	"ssh-key":     {"list", "ls"},
	"gpg-key":     {"list", "ls"},
	"event":       {"listen", "subscription view", "subscription list", "subscription ls"},
	"skill":       {"list", "ls", "search", "preview", "show", "install", "add", "update"},
	"extension":   {"list", "ls", "search", "browse", "create", "install", "upgrade", "remove", "uninstall"},
	"attestation": {"download", "trusted-root", "verify"},
	"search":      {""},
	"alias":       {""},
	"auth":        {""},
	"browse":      {""},
	"co":          {""},
	"completion":  {""},
	"config":      {""},
	"help":        {""},
	"licenses":    {""},
	"preview":     {""},
	"reference":   {""},
	"status":      {""},
	"version":     {""},
}, map[string]string{
	"rs": "ruleset", "cs": "codespace", "at": "attestation", "skills": "skill", "extensions": "extension", "ext": "extension",
	"agent-tasks": "agent-task", "agent": "agent-task", "agents": "agent-task",
})

// glabReads are the same of glab. Of the groups it leaves out, duo, minder,
// orbit and dependency-firewall hand their arguments to another program.
var glabReads = withNames(map[string][]string{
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
}, map[string]string{
	"project": "repo", "pipe": "ci", "pipeline": "ci", "sched": "schedule", "skd": "schedule",
	"var": "variable", "stacks": "stack", "cr": "container-registry", "rc": "runner-controller",
	"terraform": "opentofu", "tf": "opentofu", "ac": "artifact-central", "artifact-registry": "artifact-central", "v": "version",
})

// withNames returns reads with each group also under the other names it goes
// by.
func withNames(reads map[string][]string, names map[string]string) map[string][]string {
	all := maps.Clone(reads)
	for name, group := range names {
		all[name] = reads[group]
	}
	return all
}

// forgeValueFlags are the flags of gh and glab that take the next word as
// their value.
var forgeValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}

// forgeWrites reports whether the arguments of gh or glab, of whose groups
// reads are the subcommands that change nothing, change something on the
// forge.
func forgeWrites(args []word, reads map[string][]string) bool {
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
		return true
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

// textFlags are flags between the words of a command read as text, each with
// the value that may follow it.
const textFlags = `(-[^\s;&|]+\s+([^\s;&|-][^\s;&|]*\s+)??)*?`

// publishText finds a push or a write on a forge in a command split no further
// than its text, as in a command substitution.
var publishText = []*regexp.Regexp{
	regexp.MustCompile(`(^|[^\w.-])git(\s+[^\s;&|]+)*?\s+push\b`),
	regexp.MustCompile(`(^|[^\w.-])gh\s+([^\s;&|]+\s+)*?(pr|issue|release|repo|gist|workflow|run|secret|variable)\s+` + textFlags + `(create|new|merge|close|reopen|edit|comment|review|ready|lock|unlock|update-branch|revert|delete|develop|transfer|pin|unpin|upload|archive|unarchive|rename|fork|sync|enable|disable|run|rerun|cancel|set|remove|(?:deploy-key|autolink|artifact)\s+(?:create|new|add|edit|delete))\b`),
	// These groups are everyday words, so only flags may stand before them.
	regexp.MustCompile(`(^|[^\w.-])gh\s+` + textFlags + `((label|cache|project|discussion|codespace|cs|agent-tasks?|agents?|ssh-key|gpg-key|event\s+subscription)\s+` + textFlags + `(create|new|add|clone|copy|edit|delete|close|comment|link|unlink|mark-template|field-create|field-delete|item-add|item-archive|item-create|item-delete|item-edit|code|cp|jupyter|logs|ports|rebuild|ssh|stop)|skills?\s+publish|(extensions?|ext)\s+exec|copilot)\b`),
	regexp.MustCompile(`(^|[^\w.-])glab\s+([^\s;&|]+\s+)*?(mr|issue|incident|work-items|todo|release|repo|project|snippet|stacks?|ci|pipe|pipeline|schedule|sched|skd|variable|var|label|milestone|securefile|packages|container-registry|cr|deploy-key|deploy-token|ssh-key|gpg-key|token|service-account|runner|runner-controller|rc|cluster(?:\s+agent)?|security|opentofu|terraform|tf|artifact-central|ac|artifact-registry)\s+` + textFlags + `([^\s;&|]+\s+)??(create|new|add|import|im|set|edit|update|overwrite|delete|del|remove|rm|merge|accept|close|resolve|reopen|open|note|comment|approve|revoke|unapprove|rebase|todo|add-todo|subscribe|sub|unsubscribe|unsub|done|upload|ul|transfer|fork|mirror|publish|run|run-trig|retry|trigger|cancel|sync|assign|unassign|rotate|rot|bootstrap|get-token|go-auth|login|clear|update-kubeconfig|enable|disable|lock|unlock|init)\b`),
	regexp.MustCompile(`(^|[^\w.-])glab\s+(duo|minder|orbit|dependency-firewall)\b`),
	// What is quoted may hold the &, ; and | that otherwise end the command.
	regexp.MustCompile(`(^|[^\w.-])(?:gh|glab)\s+([^\s;&|]+\s+)*?api\b("[^"]*"|'[^']*'|[^;&|\n])*?\s['"]?(-i*[fF]|(-i*X[\s=]*|--method[\s=]+)['"]?(\$|(?i:POST|PUT|PATCH|DELETE)\b)|--field\b|--raw-field\b|--input\b|--form\b)`),
}

// textStart is where a command starts in a text: after what ends the one before
// it or opens a substitution, and at what a shell or eval is given.
var textStart = regexp.MustCompile("[;&|()\n`]|\\b(?:ba|z|da)?sh\\s+(?:-\\S+\\s+)*-[a-zA-Z]*c[a-zA-Z]*\\s+[\"']?|\\beval\\s+[\"']?")

// textRedirect is a redirection with its target.
var textRedirect = regexp.MustCompile("(?:&|[0-9]+)?[<>]+[&|]?[ \\t]*[^\\s;&|()<>`]*")

// textSubstitution is a substitution or a subshell with no other inside it.
var textSubstitution = regexp.MustCompile("\\$?\\([^()]*\\)|`[^`()]*`")

// textDepth is how many substitutions inside each other have a command taken
// for a push unread.
const textDepth = 100

var (
	textWord   = regexp.MustCompile(`(?:"[^"]*"|'[^']*'|[^\s"'])+`)
	textQuotes = strings.NewReplacer(`"`, "", `'`, "", `\`, "")
)

// publishesText reads a command splitWords cannot split. A write publishText
// knows is found anywhere in it; where a command starts, its words are read as
// those of any other, so that a gh or glab command nobody listed is found too.
func publishesText(command string) bool {
	command = strings.ReplaceAll(command, "\\\n", "")
	for _, re := range publishText {
		if re.MatchString(command) {
			return true
		}
	}
	command = textRedirect.ReplaceAllString(command, " ")
	for range textDepth {
		for _, simple := range textStart.Split(command, -1) {
			if publishesWords(textWords(simple)) {
				return true
			}
		}
		// Each round reads the commands around the innermost substitutions,
		// with $_ in the place of those.
		outer := textSubstitution.ReplaceAllString(command, "$$_")
		if outer == command {
			return false
		}
		command = outer
	}
	return true
}

// textWords are the words of a simple command in a text, without their quotes
// and escapes.
func textWords(simple string) []word {
	var words []word
	for _, text := range textWord.FindAllString(simple, -1) {
		words = append(words, word{text: textQuotes.Replace(text)})
	}
	return words
}

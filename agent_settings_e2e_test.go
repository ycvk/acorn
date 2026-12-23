package acorn

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
)

// agentSettings gives every turn the settings it holds now.
type agentSettings struct {
	mu       sync.Mutex
	settings core.AgentSettings
	turns    []core.AgentTurn
}

func (s *agentSettings) set(settings core.AgentSettings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings = settings
}

func (s *agentSettings) SettingsForTurn(_ context.Context, turn core.AgentTurn) (core.AgentSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns = append(s.turns, turn)
	return s.settings, nil
}

// settingRequests lists the agent's requests that open a session, set it or
// prompt it, as method and text.
func settingRequests(t *testing.T, agent *acorntest.Agent) []string {
	t.Helper()
	var requests []string
	for _, entry := range agent.Log(t) {
		switch entry.Method {
		case "session/new", "session/resume", "session/load":
			requests = append(requests, entry.Method)
		case "session/set_config_option", "session/set_mode", "session/prompt":
			requests = append(requests, entry.Method+" "+entry.Text)
		}
	}
	return requests
}

// Every turn sets the session's model, its effort, then its permission mode,
// to the settings the product gives it, after it opens or reattaches the session
// and before it sends the input: a new process reattaching the session finds
// the agent's own choice again. A setting the session already has is not
// sent, and an agent with config options is never sent session/set_mode.
func TestAgentTurnSetsTheSessionsModelEffortAndMode(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{
		Models: []string{"opus", "haiku"},
		Modes:  []string{"auto", "default", "plan"},
		Turns: []acorntest.AgentTurn{
			{Steps: []acorntest.AgentStep{{Say: "one"}}},
			{Steps: []acorntest.AgentStep{{Say: "two"}}},
			{Steps: []acorntest.AgentStep{{Say: "three"}}},
		},
	})
	settings := &agentSettings{settings: core.AgentSettings{Model: "haiku", Effort: "high", Mode: "default"}}
	k := openKernelWithAgentHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, nil, settings)
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "first").ID, "completed")
	waitRun(t, k, sendOwner(t, k, thread.ID, "second").ID, "completed")
	settings.set(core.AgentSettings{Model: "opus", Mode: "default"})
	waitRun(t, k, sendOwner(t, k, thread.ID, "third").ID, "completed")

	want := []string{
		"session/new", "session/set_config_option model=haiku", "session/set_config_option effort=high", "session/set_config_option mode=default", "session/prompt first",
		"session/resume", "session/set_config_option model=haiku", "session/set_config_option effort=high", "session/set_config_option mode=default", "session/prompt second",
		"session/resume", "session/set_config_option mode=default", "session/prompt third",
	}
	if got := settingRequests(t, agent); !slices.Equal(got, want) {
		t.Fatalf("requests:\n got %q\nwant %q", got, want)
	}
	if turns := settings.turns; len(turns) != 3 || turns[0].Agent != "fake" || turns[0].SessionID != thread.ID {
		t.Fatalf("the provider saw turns %+v", turns)
	}
}

// A turn whose setting the agent does not take fails before the input is
// sent, saying what the agent offers: a value it does not offer, a choice it
// does not have, and a value it swaps for another.
func TestAgentTurnFailsOnASettingTheAgentDoesNotTake(t *testing.T) {
	for name, tc := range map[string]struct {
		script   acorntest.AgentScript
		settings core.AgentSettings
		want     string
	}{
		"a value it does not offer": {
			script:   acorntest.AgentScript{Models: []string{"opus", "haiku"}},
			settings: core.AgentSettings{Model: "gpt"},
			want:     `agent fake offers no model "gpt"; it offers opus, haiku`,
		},
		"a choice it does not have": {
			script:   acorntest.AgentScript{Modes: []string{"auto", "default"}},
			settings: core.AgentSettings{Model: "haiku"},
			want:     `agent fake offers no model to choose, and the thread asks for "haiku"`,
		},
		"an effort the model does not take": {
			script:   acorntest.AgentScript{Models: []string{"opus", "haiku"}, Efforts: map[string][]string{"opus": {"low", "max"}}},
			settings: core.AgentSettings{Model: "haiku", Effort: "max"},
			want:     `agent fake offers no effort "max"; it offers low, high`,
		},
		"a permission mode it does not offer": {
			script:   acorntest.AgentScript{Models: []string{"opus", "haiku"}, Modes: []string{"auto", "default"}},
			settings: core.AgentSettings{Model: "haiku", Mode: "plan"},
			want:     `agent fake offers no permission mode "plan"; it offers auto, default`,
		},
		"a value it swaps": {
			script:   acorntest.AgentScript{Models: []string{"opus", "haiku"}, Coerce: map[string]string{"haiku": "opus"}},
			settings: core.AgentSettings{Model: "haiku"},
			want:     `agent fake set the model to "opus" when asked for "haiku"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.script.Turns = []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "never"}}}}
			agent := acorntest.NewAgent(t, tc.script)
			k := openKernelWithAgentHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, nil, &agentSettings{settings: tc.settings})
			defer closeKernel(t, k)
			thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			failure := waitFailed(t, k, sendOwner(t, k, thread.ID, "hello").ID)
			if !strings.Contains(failure, core.ErrAgentSetting.Error()) || !strings.Contains(failure, tc.want) {
				t.Fatalf("the run failed with %q, want %q", failure, tc.want)
			}
			if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 0 {
				t.Fatalf("the agent was prompted: %+v", prompts)
			}
		})
	}
}

// failingSettings fails every turn's settings.
type failingSettings struct{}

func (failingSettings) SettingsForTurn(context.Context, core.AgentTurn) (core.AgentSettings, error) {
	return core.AgentSettings{}, errors.New("read the agent's settings: disk I/O error")
}

// A turn whose settings cannot be read fails before the agent starts.
func TestAgentTurnFailsWhenItsSettingsCannotBeRead(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "never"}}}}})
	k := openKernelWithAgentHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, nil, failingSettings{})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	if failure := waitFailed(t, k, sendOwner(t, k, thread.ID, "hello").ID); !strings.Contains(failure, "disk I/O error") {
		t.Fatalf("the run failed with %q", failure)
	}
	if started := agent.Logged(t, "initialize"); len(started) != 0 {
		t.Fatalf("the agent started: %+v", started)
	}
}

// An agent that reports its permission modes only as the session's modes is
// set with session/set_mode.
func TestAgentWithOnlyModesIsSetBySetMode(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{
		Modes:     []string{"auto", "default"},
		ModesOnly: true,
		Turns:     []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "one"}}}},
	})
	k := openKernelWithAgentHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, nil, &agentSettings{settings: core.AgentSettings{Mode: "default"}})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "first").ID, "completed")
	if got, want := settingRequests(t, agent), []string{"session/new", "session/set_mode default", "session/prompt first"}; !slices.Equal(got, want) {
		t.Fatalf("requests:\n got %q\nwant %q", got, want)
	}
}

// Without settings the agent keeps its own choices and is sent none.
func TestAgentTurnWithoutSettingsSetsNothing(t *testing.T) {
	for name, settings := range map[string]core.AgentSettingsProvider{
		"no provider":    nil,
		"empty settings": &agentSettings{},
	} {
		t.Run(name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{
				Models: []string{"opus", "haiku"},
				Modes:  []string{"auto", "default"},
				Turns:  []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "one"}}}},
			})
			k := openKernelWithAgentHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, nil, settings)
			defer closeKernel(t, k)
			thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			waitRun(t, k, sendOwner(t, k, thread.ID, "first").ID, "completed")
			if got, want := settingRequests(t, agent), []string{"session/new", "session/prompt first"}; !slices.Equal(got, want) {
				t.Fatalf("requests:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// The kernel reads the models an agent offers and the permission modes: by
// session/options when the agent declares it, else from a new session, with
// grouped values listed flat and other choices left out; an agent that only
// reports modes offers a permission mode alone. A model has the effort the
// session offers once set to it, from the least to the most, and with
// session/options, where nothing is set, only the current model has any.
func TestKernelReadsTheAgentsOptions(t *testing.T) {
	values := func(ids ...string) []core.AgentValue {
		listed := make([]core.AgentValue, 0, len(ids))
		for _, id := range ids {
			listed = append(listed, core.AgentValue{ID: id, Name: acorntest.ValueName(id)})
		}
		return listed
	}
	described := func(item string, listed []core.AgentValue) []core.AgentValue {
		out := slices.Clone(listed)
		for i := range out {
			out[i].Description = "the " + out[i].ID + " " + item
		}
		return out
	}
	leveled := func(listed []core.AgentValue, efforts ...*core.AgentChoice) []core.AgentValue {
		for i := range listed {
			listed[i].Effort = efforts[i]
		}
		return listed
	}
	low := &core.AgentChoice{Current: "low", Values: described("effort", values("low", "high"))}
	for name, tc := range map[string]struct {
		script  acorntest.AgentScript
		model   *core.AgentChoice
		mode    *core.AgentChoice
		request []string
	}{
		"by session/options": {
			script:  acorntest.AgentScript{SessionOptions: true, Models: []string{"opus", "haiku"}, Modes: []string{"auto", "default"}},
			model:   &core.AgentChoice{Current: "opus", Values: leveled(described("model", values("opus", "haiku")), low, nil)},
			mode:    &core.AgentChoice{Current: "auto", Values: described("mode", values("auto", "default"))},
			request: []string{"session/options"},
		},
		"from a new session, grouped": {
			script: acorntest.AgentScript{
				GroupModels: true, Models: []string{"opus", "haiku", "nano"}, Modes: []string{"auto", "default"},
				Efforts: map[string][]string{"haiku": {"xhigh", "medium", "low"}, "nano": {}},
			},
			model: &core.AgentChoice{Current: "opus", Values: leveled(described("model", values("opus", "haiku", "nano")),
				low, &core.AgentChoice{Current: "low", Values: described("effort", values("low", "medium", "xhigh"))}, nil)},
			mode:    &core.AgentChoice{Current: "auto", Values: described("mode", values("auto", "default"))},
			request: []string{"session/new", "session/set_config_option", "session/set_config_option"},
		},
		"modes only": {
			script:  acorntest.AgentScript{ModesOnly: true, Modes: []string{"auto", "default"}},
			mode:    &core.AgentChoice{Current: "auto", Values: values("auto", "default")},
			request: []string{"session/new"},
		},
		"no choices": {
			script:  acorntest.AgentScript{SessionOptions: true},
			request: []string{"session/options"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, tc.script)
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			defer closeKernel(t, k)
			dir := t.TempDir()
			options, err := k.AgentOptions(context.Background(), "fake", dir)
			if err != nil {
				t.Fatal(err)
			}
			if !sameChoice(options.Model, tc.model) || !sameChoice(options.Mode, tc.mode) {
				t.Fatalf("options: model %+v, mode %+v", options.Model, options.Mode)
			}
			requests := []string{}
			for _, entry := range agent.Log(t) {
				if strings.HasPrefix(entry.Method, "session/") {
					requests = append(requests, entry.Method)
				}
			}
			if !slices.Equal(requests, tc.request) {
				t.Fatalf("requests = %q, want %q", requests, tc.request)
			}
			if started := agent.Logged(t, "initialize"); len(started) != 1 || !sameDir(t, started[0].Cwd, dir) {
				t.Fatalf("the agent started as %+v, want in %s", started, dir)
			}
		})
	}
	t.Run("needs a login", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{NeedsLogin: true, Models: []string{"opus"}})
		k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
		defer closeKernel(t, k)
		if _, err := k.AgentOptions(context.Background(), "fake", t.TempDir()); err == nil || !strings.Contains(err.Error(), "agent fake needs a login") {
			t.Fatalf("options of an agent that needs a login: %v", err)
		}
	})
	t.Run("an agent the config does not name", func(t *testing.T) {
		k := openKernel(t, serveModel(t, acorntest.NewModel(), ""), core.ApprovalRules{})
		defer closeKernel(t, k)
		if _, err := k.AgentOptions(context.Background(), "fake", t.TempDir()); !errors.Is(err, core.ErrUnknownAgent) {
			t.Fatalf("options of an unknown agent: %v", err)
		}
	})
}

func sameChoice(got, want *core.AgentChoice) bool {
	if got == nil || want == nil {
		return got == want
	}
	return reflect.DeepEqual(got, want)
}

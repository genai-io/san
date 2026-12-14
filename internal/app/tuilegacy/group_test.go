package tuilegacy

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/tests/integration/testutil"
)

func TestGroupBatchSummarySurvivesPersistence(t *testing.T) {
	store := testutil.OpenSessionStore(t, t.TempDir())
	m := commitTestModel()
	m.features.Agent = &runtime.Runtime{}
	m.conv.Stream.Active = true
	m.grp.unattended = 2
	m.deliverMemberMessages("test", group.Member{}, []group.Message{
		{From: "api", Subject: "API ready", Content: "first finding"},
		{From: "web", Subject: "UI ready", Content: "second finding"},
	})
	live := m.conv.Messages[0]
	rec := mustCreateSession(t, store, session.CreateOptions{ID: "group-batch", AgentID: "main"})
	message := core.UserMessage(live.Content, nil)
	message.ID = live.ID
	if err := testutil.AppendMessages(rec, []core.Message{message}); err != nil {
		t.Fatal(err)
	}
	history, err := store.Read(t.Context(), "group-batch")
	if err != nil {
		t.Fatal(err)
	}
	for _, messages := range [][]core.ChatMessage{m.conv.Messages, store.ChatRows(history)} {
		view := ansi.Strip(chat.RenderSingleMessage(chat.RenderContext{Messages: messages, Width: 80}, 0))
		for _, want := range []string{"From @api: API ready", "(+1 more)", "unattended 2"} {
			if !strings.Contains(view, want) {
				t.Fatalf("group summary lost %q: %q", want, view)
			}
		}
	}
}

func TestParseGroupJoin(t *testing.T) {
	type want struct {
		name, member, role string
		hold               bool
	}
	for args, w := range map[string]want{
		"":            {"default", "", "", false},
		"shop --hold": {"shop", "", "", true},
		"shop --as @web --role owns the checkout": {"shop", "web", "owns the checkout", false},
		`--role "runs 0042" --as migrate`:         {"default", "migrate", "runs 0042", false},
	} {
		name, member, role, mode := parseGroupJoin(args)
		if got := (want{name, member, role, mode}); got != w {
			t.Errorf("parseGroupJoin(%q) = %+v, want %+v", args, got, w)
		}
	}
}

func TestGroupSuggestionsWalkSubcommandsThenValues(t *testing.T) {
	names := func(args string) []string {
		var out []string
		for _, s := range groupSuggestions(args) {
			out = append(out, s.Name)
		}
		return out
	}
	if got := names(""); !slices.Equal(got, []string{"group join", "group list", "group disband"}) { // outside a group: no members, leave, mode or kick
		t.Errorf("outside a group /group offers %v, want only what applies", got)
	}
	if got := names("join shop --as web "); !slices.Equal(got, []string{"group join shop --as web --hold", "group join shop --as web --role"}) {
		t.Errorf("/group join shop --as web offers %v, want the flags not yet given", got)
	}
	if got := names("join shop --role "); got != nil {
		t.Errorf("a value comes after --role, offered %v", got)
	}
	if got := names("hold "); !slices.Equal(got, []string{"group hold on", "group hold off"}) {
		t.Errorf("/group mode offers %v", got)
	}
	if got := names("join "); len(got) == 0 {
		t.Error("/group join offers no group")
	}
	if got := names("list x"); got != nil {
		t.Errorf("list takes no argument, offered %v", got)
	}
}

func TestRosterChangesSayWhatHappened(t *testing.T) {
	entry := func(name string, hold, online bool) rosterEntry {
		return rosterEntry{Member: group.Member{Name: name, Hold: hold, Role: "r", Cwd: "/w"}, online: online}
	}
	prev := map[string]rosterEntry{
		"s-self": entry("web", false, true),
		"s-api":  entry("api", false, true),
		"s-mig":  entry("migrate", false, true),
		"s-gone": entry("old", false, true),
	}
	next := map[string]rosterEntry{
		"s-self": entry("web", true, true), // own changes are not reported
		"s-api":  entry("api", false, false),
		"s-mig":  entry("migrate", true, true),
		"s-new":  entry("qa", false, true),
	}
	var got []string
	for _, c := range rosterChanges("shop", "s-self", prev, next) {
		got = append(got, c.line+" | "+c.text)
	}
	// Presence and mode are shown, not told: SendMessage's result says them.
	want := []string{
		"@api went offline | ",
		"@migrate now holds messages | ",
		"@old left | Group shop: @old left",
		"@qa joined — r | Group shop: @qa joined — r (/w)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rosterChanges =\n%q\nwant\n%q", got, want)
	}
}

func TestAHoldingMembersMessagesRideOnTheNextInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "migrate", Hold: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Leave() })
	home, _ := os.UserHomeDir()
	inbox := filepath.Join(home, ".san", "groups", "shop", "migrate.inbox")
	msg := group.Message{From: "api", To: "migrate", Content: "run 0043 next", SentAt: time.Now()}
	if err := atomicfile.WriteJSON(filepath.Join(inbox, "1-api.json"), msg, 0o600); err != nil {
		t.Fatal(err)
	}

	m := &model{}
	if got := m.attachWaitingMessages(core.UserMessage("is the migration done?", nil)).Text(); got != "is the migration done?" {
		t.Errorf("attached without the person typing: %q", got)
	}
	m.grp.userTyped = true
	got := m.attachWaitingMessages(core.UserMessage("is the migration done?", nil)).Text()
	for _, want := range []string{"is the migration done?\n\n<group-message>", "From: @api", "To: @migrate", "Unattended-Turns: 0", "run 0043 next"} {
		if !strings.Contains(got, want) {
			t.Errorf("attached input lacks %q:\n%s", want, got)
		}
	}
	if left := group.Inbox(); len(left) != 0 {
		t.Errorf("delivered messages were left in the inbox: %+v", left)
	}
}

// A session never saved can't be resumed; at exit its member leaves rather
// than staying offline for good.
func TestAnUnsavedSessionLeavesItsGroupAtExit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-new" })
	if _, err := group.Join("shop", group.Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	m := model{features: appFeatures{Session: nil}}
	m.exitGroup()
	if members := group.Members("shop"); len(members) != 0 {
		t.Errorf("members after exit = %+v, want none", members)
	}
}

func TestMemberColorsGoInOrderOfArrivalAndStay(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 9, 30, 10, min, 0, 0, time.UTC) }
	entry := func(id, name string, min int) rosterEntry {
		return rosterEntry{Member: group.Member{SessionID: id, Name: name, JoinedAt: at(min)}}
	}
	var m model
	m.placeMemberColors(map[string]rosterEntry{"s-self": entry("s-self", "web", 0), "s-2": entry("s-2", "qa", 2), "s-1": entry("s-1", "api", 1)}, "s-self")
	m.placeMemberColors(map[string]rosterEntry{"s-0": entry("s-0", "aaa", 3), "s-1": entry("s-1", "api", 1)}, "s-self")
	want := map[string]int{"api": 0, "qa": 1, "aaa": 2}
	if !maps.Equal(m.grp.colors, want) {
		t.Errorf("colors = %v, want %v (self skipped, earlier members keep theirs)", m.grp.colors, want)
	}
}

// The loop runs only in a group: none outside one, one per membership, and it
// ends with the tick that finds the session gone from its group.
func TestTheGroupLoopRunsOnlyWhileInAGroup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := &model{features: appFeatures{Session: nil}}
	if m.startGroupPolling() != nil {
		t.Fatal("a loop started outside any group")
	}
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	if m.startGroupPolling() == nil || m.startGroupPolling() != nil {
		t.Fatal("want exactly one loop once in a group")
	}
	_ = group.Leave()
	if next := m.handleMemberMsg(memberMsg{status: group.NotJoined}); m.grp.polling || next != nil {
		t.Error("the loop outlived the membership")
	}
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Leave() })
	if m.startGroupPolling() == nil {
		t.Error("rejoining did not start the loop again")
	}
}

// Other members read this session's state from its member file: written as
// the session goes idle, runs a turn, or stops on an approval.
func TestMemberStateFollowsTheSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Leave() })
	m := &model{features: appFeatures{Agent: &runtime.Runtime{}}, conv: chat.NewModel(80)}
	state := func() group.State { return group.Members("shop")[0].State }

	m.syncGroupState()
	if got := state(); got != group.Idle {
		t.Errorf("idle session wrote %q", got)
	}
	m.conv.Stream.Active = true
	m.syncGroupState()
	if got := state(); got != group.Working {
		t.Errorf("running turn wrote %q", got)
	}
	m.userPrompts.active = &chat.UserPromptRequest{Permission: &runtime.PermGateRequest{}}
	m.syncGroupState()
	if got := state(); got != group.Approval {
		t.Errorf("parked approval wrote %q", got)
	}
}

func TestInAGroupCompletionLeadsWithMembers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Leave() })
	var got []string
	for _, s := range groupSuggestions("") {
		got = append(got, s.Name)
	}
	want := []string{"group members", "group leave", "group hold", "group kick", "group list", "group disband"}
	if !slices.Equal(got, want) {
		t.Errorf("in a group /group offers %v, want %v", got, want)
	}
}

// The session name is the member name: a named session joins under it, and
// renaming it in a group renames the member, with --role setting what it owns.
func TestTheSessionNameIsTheMemberName(t *testing.T) {
	m, store := resumedModel(t, nil)
	group.BindSession(m.sessionID)
	m.env.SessionName = "API Server"
	m.groupCommand("join shop")
	t.Cleanup(func() { _ = group.Leave() })
	if _, self := group.Current(); self.Name != "api-server" {
		t.Fatalf("joined as @%s, want the session name", self.Name)
	}
	note, err := m.renameSession("网关", "owns the HTTP layer")
	if err != nil {
		t.Fatal(err)
	}
	if _, self := group.Current(); self.Name != "网关" || self.Role != "owns the HTTP layer" || m.env.SessionName != "网关" {
		t.Fatalf("after /name: %+v, session %q", self, m.env.SessionName)
	}
	if !strings.Contains(note, "@网关 in shop") || !strings.Contains(m.grp.blob, "网关") {
		t.Errorf("note %q, persisted membership %q", note, m.grp.blob)
	}
	attrs, err := store.Attrs(t.Context(), m.sessionID())
	if err != nil || attrs.Title != "网关" {
		t.Fatalf("renamed member title was not durable user intent: %+v %v", attrs, err)
	}
}

func TestRosterChangesSayRenamesAndRoles(t *testing.T) {
	member := func(name, role string) rosterEntry {
		return rosterEntry{Member: group.Member{Name: name, Role: role}, online: true}
	}
	prev := map[string]rosterEntry{"s-a": member("api", "r"), "s-b": member("web", "r")}
	next := map[string]rosterEntry{"s-a": member("gateway", "r"), "s-b": member("web", "owns UI")}
	var got []string
	for _, c := range rosterChanges("shop", "s-self", prev, next) {
		got = append(got, c.text)
	}
	want := []string{"Group shop: @api is now @gateway — r", "Group shop: @web now: owns UI"}
	if !slices.Equal(got, want) {
		t.Errorf("rosterChanges = %q, want %q", got, want)
	}
}

// /fork or /resume leaves the previous session's group with that session, and
// says so instead of dropping out silently.
func TestASessionSwitchSaysItLeftTheGroup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-old" })
	if _, err := group.Join("shop", group.Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	m := &model{conv: chat.NewModel(80), features: appFeatures{sessionID: "s-new", Reminder: reminder.NewQueue()}}
	m.releaseGroupOnSwitch()
	if g, _ := group.Current(); g != "" {
		t.Fatalf("still in %s after the switch", g)
	}
	if n := len(m.conv.Messages); n != 1 || !strings.Contains(m.conv.Messages[0].Content, "Out of group shop") {
		t.Errorf("notices = %+v", m.conv.Messages)
	}
	if members := group.Members("shop"); len(members) != 1 || members[0].Online() {
		t.Errorf("the previous session's member should stay, offline: %+v", members)
	}
}

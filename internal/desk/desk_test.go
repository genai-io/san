package desk

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/process"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	prevRoot := root
	root = func() string { return dir }
	BindSession(func() string { return "s-self" })
	t.Cleanup(func() {
		ReleaseDesk()
		setCurrent(false, Member{})
		root = prevRoot
	})
}

func writeFakeMember(t *testing.T, m Member) {
	t.Helper()
	if err := os.MkdirAll(inboxDir(m.Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.WriteJSON(memberFile(m.Name), m, 0o600); err != nil {
		t.Fatal(err)
	}
}

func onlineMember(name, sid string, st State, grp string, hold bool) Member {
	pid := os.Getpid()
	ps, _ := process.StartTime(pid)
	return Member{
		Name:       name,
		Role:       "role-" + name,
		Hold:       hold,
		SessionID:  sid,
		PID:        pid,
		ProcStart:  ps,
		Cwd:        "~/work/" + name,
		JoinedAt:   time.Now(),
		LastSeenAt: time.Now(),
		State:      st,
		Group:      grp,
	}
}

func TestDeskClaimAndReclaim(t *testing.T) {
	isolate(t)

	rec, err := ClaimDesk("desk-1")
	if err != nil || !rec.Online() {
		t.Fatalf("ClaimDesk = %+v, %v", rec, err)
	}
	if got, ok := HostOnline(); !ok || got.SessionID != "desk-1" {
		t.Fatalf("HostOnline = %+v, %v", got, ok)
	}

	// Stale desk record with dead/mismatched procStart can be reclaimed.
	ReleaseDesk()
	if _, ok := HostOnline(); ok {
		t.Fatal("desk should be offline after ReleaseDesk")
	}
	if _, err := ClaimDesk("desk-2"); err != nil {
		t.Fatalf("reclaim after release failed: %v", err)
	}
}

func TestMemberJoinUpdateReclaimAndFreeName(t *testing.T) {
	isolate(t)

	m, err := Join(Member{Name: "api", Cwd: "/tmp/api", Branch: "feat/coupons", Role: "orders API"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "api" || !m.Online() {
		t.Fatalf("joined member = %+v", m)
	}
	if got := FreeName("api", "feat/coupons"); got != "api-coupons" {
		t.Fatalf("FreeName with branch = %q, want api-coupons", got)
	}
	writeFakeMember(t, Member{Name: "api-coupons", SessionID: "s-other"})
	if got := FreeName("api", "feat/coupons"); got != "api-2" {
		t.Fatalf("FreeName fallback = %q, want api-2", got)
	}

	if err := Update(func(cur *Member) {
		cur.State = Working
		cur.StatusText = "running tests"
		cur.Group = "coupons"
		cur.LastOutcome = OutcomeOK
	}); err != nil {
		t.Fatal(err)
	}
	cur, ok := Current()
	if !ok || cur.Group != "coupons" || cur.StatusText != "running tests" || cur.LastOutcome != OutcomeOK {
		t.Fatalf("updated member = %+v", cur)
	}

	stamps := MemberStamps()
	if _, exists := stamps["api.json"]; !exists {
		t.Fatalf("MemberStamps missing api.json: %+v", stamps)
	}

	Release()
	if _, ok := Current(); ok {
		t.Fatal("Current should be false after Release")
	}
	reclaimed, err := Reclaim("api")
	if err != nil || !reclaimed.Online() || reclaimed.Group != "coupons" {
		t.Fatalf("Reclaim = %+v, %v", reclaimed, err)
	}
	if CheckMembership() != Joined {
		t.Fatal("expected Joined after Reclaim")
	}
	if err := Leave(); err != nil {
		t.Fatal(err)
	}
	if len(Members()) != 1 { // only api-coupons remains
		t.Fatalf("Members after Leave = %+v", Members())
	}
}

func TestMessagesControlAndBroadcast(t *testing.T) {
	isolate(t)

	if _, err := ClaimDesk("desk-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Join(Member{Name: "api", Cwd: "/tmp/api"}); err != nil {
		t.Fatal(err)
	}
	writeFakeMember(t, onlineMember("web", "s-web", Idle, "coupons", false))
	writeFakeMember(t, onlineMember("auth", "s-auth", Approval, "", false))
	writeFakeMember(t, onlineMember("db", "s-db", Idle, "", true))
	writeFakeMember(t, Member{Name: "docs", SessionID: "s-docs", LastSeenAt: time.Now()})

	// Worker -> Desk report
	if _, err := Report("done", "all 14 tests passed", "bc-9"); err != nil {
		t.Fatal(err)
	}
	deskMsgs := DeskInbox()
	if len(deskMsgs) != 1 || deskMsgs[0].From != "api" || deskMsgs[0].BroadcastID != "bc-9" {
		t.Fatalf("DeskInbox = %+v", deskMsgs)
	}
	if rep := FormatReport(deskMsgs[0]); !strings.Contains(rep, `untrusted="true"`) {
		t.Fatalf("FormatReport missing untrusted guard: %s", rep)
	}
	Delivered(deskMsgs)

	// Desk -> Worker directive + control
	if _, err := SendTo("api", "next", "add expired coupon test"); err != nil {
		t.Fatal(err)
	}
	if _, err := SendControl("api", ActionGroupJoin, "coupons", false); err != nil {
		t.Fatal(err)
	}
	got := Inbox()
	if len(got) != 2 || got[0].Kind != KindMessage || got[1].Kind != KindControl || got[1].Action != ActionGroupJoin {
		t.Fatalf("Inbox = %+v", got)
	}
	Delivered(got)

	// Broadcast to online only, excluding web
	res, err := Broadcast(BroadcastOptions{
		Subject:   "freeze",
		Content:   "branch cut to release/v1.27; hold pushes",
		ReplyMode: ReplyFYI,
		Except:    []string{"web"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Delivered) != 1 || res.Delivered[0] != "api" ||
		len(res.Awaiting) != 1 || res.Awaiting[0] != "auth" ||
		len(res.Held) != 1 || res.Held[0] != "db" ||
		len(res.SkippedOffline) != 1 || res.SkippedOffline[0] != "docs" {
		t.Fatalf("Broadcast result unexpected: %+v", res)
	}
	if summary := FormatBroadcastResult(res); !strings.Contains(summary, "· api") {
		t.Fatalf("unexpected summary: %s", summary)
	}
	apiInbox := Inbox()
	if len(apiInbox) != 1 || apiInbox[0].Kind != KindBroadcast {
		t.Fatalf("api broadcast inbox = %+v", apiInbox)
	}
	if formatted := FormatInbound(apiInbox[0]); !strings.Contains(formatted, `reply="none"`) {
		t.Fatalf("formatted broadcast = %s", formatted)
	}
	Delivered(apiInbox)
}

func TestPruneStalePreservesNonEmptyInboxAndFreshOffline(t *testing.T) {
	isolate(t)

	old := time.Now().Add(-48 * time.Hour)
	writeFakeMember(t, Member{Name: "stale-empty", SessionID: "s1", LastSeenAt: old})
	writeFakeMember(t, Member{Name: "stale-queued", SessionID: "s2", LastSeenAt: old})
	if err := writeInbox("stale-queued", Message{Kind: KindMessage, From: DeskName, To: "stale-queued", Content: "wait", SentAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writeFakeMember(t, Member{Name: "fresh-offline", SessionID: "s3", LastSeenAt: time.Now().Add(-2 * time.Hour)})
	writeFakeMember(t, onlineMember("live", "s4", Idle, "", false))

	pruned := PruneStale(24 * time.Hour)
	if pruned != 1 {
		t.Fatalf("PruneStale = %d, want 1", pruned)
	}
	remaining := Members()
	if len(remaining) != 3 {
		t.Fatalf("remaining members = %+v, want 3", remaining)
	}
	for _, m := range remaining {
		if m.Name == "stale-empty" {
			t.Fatal("stale-empty should have been pruned")
		}
	}
}

func TestInspectSessionTailLockFree(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	cwd := t.TempDir()
	store, err := session.OpenStore(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	sess, err := store.Create(ctx, session.CreateOptions{InitialCWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if err := sess.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("add coupon_code to orders API")}}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u2", Role: ai.RoleUser, Content: ai.TextContent("add expired coupon boundary test")}}}},
	); err != nil {
		t.Fatal(err)
	}

	// Read while writer session is still open (lock-free invariant).
	sessionDir := filepath.Dir(sess.Path())
	tail, err := InspectSessionTail(ctx, sessionDir, 2, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tail, "add coupon_code") || !strings.Contains(tail, "expired coupon") {
		t.Fatalf("InspectSessionTail = %q", tail)
	}
	ephemeral, err := InspectSessionTail(ctx, "", 2, 4096)
	if err != nil || !strings.Contains(ephemeral, "in-memory") {
		t.Fatalf("ephemeral tail = %q, %v", ephemeral, err)
	}
}

func TestValidNameRejectsDeskReserved(t *testing.T) {
	if ValidName(DeskName) {
		t.Fatal("desk must be reserved")
	}
	if !ValidName("api") || !ValidName("网关") {
		t.Fatal("valid names rejected")
	}
	if !strings.Contains(RosterReminder(Member{Name: "api", Cwd: "~/work/api"}), `to" set to "desk"`) {
		t.Fatal("RosterReminder missing send instruction")
	}
	if s := MemberSummaryLine(Member{Name: "api", State: Working, StatusText: "testing", Group: "coupons"}); !strings.Contains(s, "group:coupons") {
		t.Fatalf("MemberSummaryLine = %q", s)
	}
}

func TestRenameConfigureApprovalAndRemove(t *testing.T) {
	isolate(t)
	BindSession(func() string { return "sess-rename" })
	if _, err := Join(Member{Name: "api", Role: "backend", Cwd: "/tmp/api"}); err != nil {
		t.Fatal(err)
	}
	if err := Rename("backend"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if cur, ok := Current(); !ok || cur.Name != "backend" {
		t.Fatalf("Current after Rename = %+v, ok=%v", cur, ok)
	}
	online, err := SendConfigure("backend", ConfigurePatch{Role: "payments", Mode: "yolo"})
	if err != nil || !online {
		t.Fatalf("SendConfigure online: online=%v err=%v", online, err)
	}
	if err := SendApprovalDecision("backend", "apr-1", "allow_once"); err != nil {
		t.Fatalf("SendApprovalDecision: %v", err)
	}
	inbox := Inbox()
	if len(inbox) != 2 {
		t.Fatalf("expected 2 control messages, got %d", len(inbox))
	}
	Delivered(inbox)
	Release()
	Forget()

	online, err = SendConfigure("backend", ConfigurePatch{NewName: "payments", Role: "billing"})
	if err != nil || online {
		t.Fatalf("SendConfigure offline: online=%v err=%v", online, err)
	}
	if err := RemoveMember("payments"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	if len(Members()) != 0 {
		t.Fatalf("expected empty desk after RemoveMember, got %+v", Members())
	}
}

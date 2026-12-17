package group

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/process"
)

// isolate points the package at a fresh root and leaves no membership behind.
func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	root = func() string { return dir }
	BindSession(func() string { return "s-self" })
	t.Cleanup(func() { setCurrent("", Member{}) })
}

// writeMember writes a member file the way another process would.
func writeMember(t *testing.T, g string, m Member) {
	t.Helper()
	if err := os.MkdirAll(inboxDir(g, m.Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.WriteJSON(memberFile(g, m.Name), m, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestListingColumns(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "林", SessionID: "s-other"})
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	got := Listing()
	if !strings.Contains(got, "* @api  idle") || !strings.Contains(got, "  @林   offline") {
		t.Fatalf("misaligned states:\n%s", got)
	}
}

func TestANameIsClaimedOnce(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "web", SessionID: "s-other"})
	if _, err := Join("shop", Member{Name: "web"}); err == nil || !strings.Contains(err.Error(), "already taken") {
		t.Fatalf("joining under a taken name: err = %v", err)
	}
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Join("shop", Member{Name: "again"}); err == nil {
		t.Error("a second join from the same process was accepted")
	}
}

func TestAMessageStaysUntilDelivered(t *testing.T) {
	isolate(t)
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	msg := Message{From: "web", To: "api", Content: "rebased", SentAt: time.Now()}
	if err := atomicfile.WriteJSON(filepath.Join(inboxDir("shop", "api"), "1-web.json"), msg, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // reading twice finds it twice: reading is not delivering
		if got := Inbox(); len(got) != 1 || got[0].Content != "rebased" {
			t.Fatalf("Inbox = %+v, want the one message", got)
		}
	}
	Delivered(Inbox())
	if got := Inbox(); len(got) != 0 {
		t.Errorf("Inbox after delivery = %+v, want empty", got)
	}
}

func TestSendNamesTheMembersWhenTheNameIsWrong(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "web", Hold: true})
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Send("front", "hi", "hi"); err == nil || !strings.Contains(err.Error(), "members: web") {
		t.Errorf("unknown name: err = %v, want the member list", err)
	}
	if _, err := Send("api", "hi", "hi"); err == nil {
		t.Error("sending to yourself was accepted")
	}
	to, err := Send("web", "schema changed", "orders gained coupon_code")
	if err != nil || !to.Hold {
		t.Fatalf("Send = %+v, %v; want web, holding", to, err)
	}
	if entries, _ := os.ReadDir(inboxDir("shop", "web")); len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), "-api.json") {
		t.Errorf("web's inbox = %v, want one <time>-api.json", entries)
	}
}

func TestAMemberNoticesBeingKickedOrDisbanded(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "web"})
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	if CheckMembership() != Joined {
		t.Fatal("a fresh member does not read as joined")
	}
	if runtime.GOOS != "windows" { // a read that fails for another reason is not a kick
		_ = os.Chmod(memberFile("shop", "api"), 0)
		if CheckMembership() != Joined {
			t.Errorf("CheckMembership on an unreadable member file = %v, want Joined until it is gone", CheckMembership())
		}
	}
	_ = os.Remove(memberFile("shop", "api")) // another session ran /group kick api
	if CheckMembership() != Removed {
		t.Errorf("CheckMembership after kick = %v, want Removed", CheckMembership())
	}
	_ = os.RemoveAll(groupDir("shop")) // another session ran /group disband shop
	if CheckMembership() != Disbanded {
		t.Errorf("CheckMembership after disband = %v, want Disbanded", CheckMembership())
	}
}

func TestAResumedSessionReclaimsItsMemberOnlyIfItIsOffline(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "web", SessionID: "s-self"}) // pid 0: offline
	self, err := Reclaim("shop", "web")
	if err != nil || self.PID != os.Getpid() || !self.Online() {
		t.Fatalf("Reclaim = %+v, %v; want this process, online", self, err)
	}
	Release()
	var onDisk Member
	_ = readJSON(memberFile("shop", "web"), &onDisk)
	if onDisk.Online() {
		t.Error("a released member still reads as online")
	}

	// The same session, still running in another process.
	start, ok := process.StartTime(os.Getppid())
	if !ok {
		t.Skip("no parent process to stand in for another terminal")
	}
	writeMember(t, "shop", Member{Name: "web", SessionID: "s-self", PID: os.Getppid(), ProcStart: start})
	if _, err := Reclaim("shop", "web"); !errors.Is(err, ErrOnlineElsewhere) {
		t.Errorf("Reclaim while online elsewhere: err = %v, want ErrOnlineElsewhere", err)
	}

	writeMember(t, "shop", Member{Name: "web", SessionID: "s-fork"})
	if _, err := Reclaim("shop", "web"); err == nil {
		t.Error("reclaimed a member that belongs to another session")
	}
}

func TestAReusedPidIsNotOnline(t *testing.T) {
	m := Member{PID: os.Getpid(), ProcStart: "started-by-someone-else"}
	if m.Online() {
		t.Error("a pid with a different start time reads as online")
	}
}

func TestTheLastMemberLeavingRemovesTheGroup(t *testing.T) {
	isolate(t)
	if _, err := Join("solo", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	if err := Leave(); err != nil {
		t.Fatal(err)
	}
	if groups := Groups(); len(groups) != 0 {
		t.Errorf("Groups = %v after the last member left, want none", groups)
	}
}

func TestHomeRelative(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for path, want := range map[string]string{
		home:                              "~",
		filepath.Join(home, "src", "api"): filepath.Join("~", "src", "api"),
		home + "x/api":                    home + "x/api", // a sibling, not under home
		filepath.Join(string(filepath.Separator), "srv", "api"): filepath.Join(string(filepath.Separator), "srv", "api"),
	} {
		if got := homeRelative(path); got != want {
			t.Errorf("homeRelative(%q) = %q, want %q", path, got, want)
		}
	}
}

// The session is read when a join happens, not when it was bound: the Group
// tool joins from the agent's goroutine in a session /group never touched.
func TestAJoinIsStampedWithTheSessionAsItIsThen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	id := ""
	BindSession(func() string { return id })
	id = "s-now"
	self, err := Join("shop", Member{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Leave() })
	if self.SessionID != "s-now" {
		t.Errorf("joined as session %q, want the current one", self.SessionID)
	}
}

func TestARenameKeepsTheMembershipAndItsMessages(t *testing.T) {
	isolate(t)
	writeMember(t, "shop", Member{Name: "web", SessionID: "s-other"})
	if _, err := Join("shop", Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	msg := Message{From: "web", To: "api", Content: "rebased", SentAt: time.Now()}
	if err := atomicfile.WriteJSON(filepath.Join(inboxDir("shop", "api"), "1-web.json"), msg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Rename("web"); err == nil || !strings.Contains(err.Error(), "already taken") {
		t.Fatalf("renaming onto a taken name: err = %v", err)
	}
	if err := Rename("后端"); err != nil {
		t.Fatal(err)
	}
	if _, self := Current(); self.Name != "后端" || CheckMembership() != Joined {
		t.Fatalf("after rename: %+v, %v", self, CheckMembership())
	}
	if got := Inbox(); len(got) != 1 || got[0].Content != "rebased" {
		t.Errorf("Inbox after rename = %+v, want the waiting message", got)
	}
	var names []string
	for _, m := range Members("shop") {
		names = append(names, m.Name)
	}
	if strings.Join(names, ",") != "web,后端" {
		t.Errorf("members = %v, want the old name gone", names)
	}
	if _, err := os.Stat(inboxDir("shop", "api")); !os.IsNotExist(err) {
		t.Errorf("old inbox left behind: %v", err)
	}
}

func TestNameFromKeepsLetters(t *testing.T) {
	for in, want := range map[string]string{
		"My Awesome Session":    "my-awesome-session",
		"登录页 重构":                "登录页-重构",
		"!!!":                   "",
		strings.Repeat("长", 35): strings.Repeat("长", 30),
	} {
		if got := NameFrom(in); got != want {
			t.Errorf("NameFrom(%q) = %q, want %q", in, got, want)
		}
	}
}

// Package process provides cross-platform helpers for managing spawned child
// processes. On Unix the child becomes the leader of a new process group, so
// signals can target the leader together with descendants that inherit the
// group; descendants that call setsid (daemons, double-forks) escape the
// group and are not reached. On Windows the helpers terminate the child and
// its descendants, found by walking a process snapshot; a descendant whose
// parent already exited is not reached.
//
// It also holds the small cross-platform launchers that are not about lifecycle
// at all — OpenURL hands a URL to the OS default handler — so the per-GOOS
// command tables live in one place. ReadGitStatus is a bounded, read-only
// adapter for local Git worktree metadata; it never contacts a remote.
package process

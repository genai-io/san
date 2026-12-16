// Package process provides cross-platform helpers for managing spawned child
// processes. On Unix the child becomes the leader of a new process group, so
// signals can target the leader together with descendants that inherit the
// group; descendants that call setsid (daemons, double-forks) escape the
// group and are not reached. On Windows the helpers terminate the child and
// its descendants, found by walking a process snapshot; a descendant whose
// parent already exited is not reached.
package process

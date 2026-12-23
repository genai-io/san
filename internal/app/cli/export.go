package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/session"
)

// ExportOptions configures CLI session export.
type ExportOptions struct {
	Format   session.ExportFormat // html (default) or jsonl
	Seq      uint64               // optional branch node seq (0 = active head)
	FullTree bool                 // include all branches (html and jsonl)
	OutPath  string
}

// ExportSession writes a session from cwd's project store as a standalone HTML
// file and returns the output path. Empty sessionID exports the latest session;
// empty outPath writes san-session-<id>.html in cwd.
func ExportSession(ctx context.Context, cwd, sessionID, outPath string) (written string, err error) {
	return Export(ctx, cwd, sessionID, ExportOptions{Format: session.ExportHTML, OutPath: outPath})
}

// Export writes a session from cwd's project store as HTML or JSONL (active
// branch by default, or all branches when opts.FullTree is set).
func Export(ctx context.Context, cwd, sessionID string, opts ExportOptions) (written string, err error) {
	store, err := session.OpenStore(ctx, cwd)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	seq := opts.Seq
	if sessionID != "" {
		if id, seqText, hasAt := strings.Cut(strings.TrimSpace(sessionID), "@"); hasAt {
			if id == "" {
				return "", fmt.Errorf("missing session ID in %q", sessionID)
			}
			parsed, perr := strconv.ParseUint(seqText, 10, 64)
			if perr != nil || parsed == 0 {
				return "", fmt.Errorf("invalid branch seq %q in %q", seqText, sessionID)
			}
			if seq != 0 && seq != parsed {
				return "", fmt.Errorf("conflicting branch seq: @%d and --seq %d", parsed, seq)
			}
			sessionID = id
			seq = parsed
		}
	}
	if sessionID == "" {
		page, err := store.List(ctx, session.ListQuery{Limit: 1, WithMessages: true})
		if err != nil {
			return "", err
		}
		if len(page.Items) == 0 {
			return "", fmt.Errorf("no sessions found for %s", cwd)
		}
		sessionID = page.Items[0].SessionID
	}
	format := session.ExportFormat(strings.ToLower(string(opts.Format)))
	if format == "" {
		format = session.ExportHTML
	}
	if format != session.ExportHTML && format != session.ExportJSONL {
		return "", fmt.Errorf("unsupported export format %q (use html or jsonl)", format)
	}
	outPath := opts.OutPath
	if outPath == "" {
		outPath = filepath.Join(cwd, fmt.Sprintf("san-session-%s.%s", sessionID, format))
	}
	data, err := store.Export(ctx, sessionID, session.ExportOptions{
		Format:   format,
		Seq:      seq,
		FullTree: opts.FullTree,
	})
	if err != nil {
		return "", err
	}
	if err := atomicfile.WriteFile(outPath, data, 0o600); err != nil {
		return "", err
	}
	return outPath, nil
}

// ExportHTML renders sessionID from store as a standalone HTML document.
func ExportHTML(ctx context.Context, store *session.Store, sessionID string, w io.Writer) error {
	data, err := store.Export(ctx, sessionID, session.ExportOptions{Format: session.ExportHTML})
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

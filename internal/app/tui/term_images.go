package tui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"sync"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const maxCachedTermImages = 64

type termImageKey struct {
	digest  [32]byte
	maxCols int
}

// termImageCache transmits Kitty virtual placements once via tea.Raw and caches
// their Unicode placeholder grids for cell-grid rendering and scrollback.
// Safe on a nil receiver (disables inline previews).
type termImageCache struct {
	mu       sync.Mutex
	protocol chat.ImageProtocol
	nextID   uint32
	entries  map[termImageKey]string
	order    []termImageKey
}

func newDefaultTermImageCache() *termImageCache {
	return newTermImageCache(chat.DetectImageProtocol(os.Getenv))
}

func newTermImageCache(protocol chat.ImageProtocol) *termImageCache {
	if protocol == chat.ImageProtocolNone {
		return nil
	}
	return &termImageCache{
		protocol: protocol,
		nextID:   randomKittyID(),
		entries:  make(map[termImageKey]string),
	}
}

func randomKittyID() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		if id := binary.BigEndian.Uint32(b[:]) & 0xFFFFFF; id != 0 {
			return id
		}
	}
	return 1
}

func (c *termImageCache) Enabled() bool {
	return c != nil && c.protocol != chat.ImageProtocolNone
}

func (c *termImageCache) allocIDLocked() uint32 {
	id := c.nextID
	if id == 0 || id > 0xFFFFFF {
		id = 1
	}
	c.nextID = id + 1
	if c.nextID > 0xFFFFFF {
		c.nextID = 1
	}
	return id
}

func inlineImageMaxCols(termWidth int) int {
	if termWidth <= 4 {
		return 0
	}
	// Reserve 2 columns for left indent and 2 columns margin so rows never wrap.
	return min(chat.MaxInlineImageCols, termWidth-4)
}

func termImageCacheKey(img ai.Image, maxCols int) termImageKey {
	h := sha256.New()
	h.Write([]byte(img.MediaType))
	h.Write([]byte{0})
	h.Write([]byte(img.Data))
	var sum [32]byte
	h.Sum(sum[:0])
	return termImageKey{digest: sum, maxCols: maxCols}
}

// Prepare ensures img has been transmitted for termWidth, returning a tea.Raw
// command on first transmission and nil on cache hits.
func (c *termImageCache) Prepare(img ai.Image, termWidth int) (tea.Cmd, bool) {
	if !c.Enabled() || img.Data == "" {
		return nil, false
	}
	maxCols := inlineImageMaxCols(termWidth)
	if maxCols <= 0 {
		return nil, false
	}
	key := termImageCacheKey(img, maxCols)

	c.mu.Lock()
	if _, ok := c.entries[key]; ok {
		c.mu.Unlock()
		return nil, true
	}
	id := c.allocIDLocked()
	c.mu.Unlock()

	transmit, grid, _, _, ok := chat.EncodeKittyInlineImage(img, id, maxCols, chat.MaxInlineImageRows)
	if !ok {
		return nil, false
	}

	c.mu.Lock()
	if _, exists := c.entries[key]; exists {
		c.mu.Unlock()
		return nil, true
	}
	if len(c.order) >= maxCachedTermImages {
		delete(c.entries, c.order[0])
		copy(c.order, c.order[1:])
		c.order[len(c.order)-1] = key
	} else {
		c.order = append(c.order, key)
	}
	c.entries[key] = grid
	c.mu.Unlock()

	return tea.Raw(transmit), true
}

// Lookup returns the cached placeholder grid for img at termWidth, or "".
func (c *termImageCache) Lookup(img ai.Image, termWidth int) string {
	if !c.Enabled() || img.Data == "" {
		return ""
	}
	maxCols := inlineImageMaxCols(termWidth)
	if maxCols <= 0 {
		return ""
	}
	key := termImageCacheKey(img, maxCols)
	c.mu.Lock()
	grid := c.entries[key]
	c.mu.Unlock()
	return grid
}

// PrepareMessages scans msgs for non-error tool results containing image blocks
// and prepares any images not yet transmitted at termWidth.
func (c *termImageCache) PrepareMessages(msgs []core.ChatMessage, termWidth int) []tea.Cmd {
	if !c.Enabled() || termWidth <= 4 {
		return nil
	}
	var cmds []tea.Cmd
	for _, msg := range msgs {
		if msg.ToolResult == nil || msg.ToolResult.IsError {
			continue
		}
		for _, block := range msg.ToolResult.Content {
			if block.Type != ai.BlockImage || block.Image == nil || block.Image.Data == "" {
				continue
			}
			if cmd, ok := c.Prepare(*block.Image, termWidth); ok && cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	return cmds
}

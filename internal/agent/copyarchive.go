package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// CopyBlock is a transcript entry plus the metadata needed to fold it.
type CopyBlock struct {
	Text    string `json:"text"`
	Kind    string `json:"kind,omitempty"`
	Fold    string `json:"fold,omitempty"`
	Command string `json:"command,omitempty"`
}

var snapshotName = regexp.MustCompile(`^(\d{4,})(?:-(compact|handoff)(\d+))?\.json$`)

// apiSuffix names the file beside a snapshot that holds the wire format its
// messages are in. A snapshot without one is in the format of the tier the
// session has, or had when it left its last tier: see markSnapshots.
const apiSuffix = ".api"

// markSnapshots gives every snapshot in edits that has no format mark the
// format api.
func (s *Session) markSnapshots(api string) {
	root, err := openDir(s.Dir, "edits")
	if err != nil {
		return
	}
	defer root.Close()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	have := map[string]bool{}
	for _, f := range files {
		have[f.Name()] = true
	}
	for _, f := range files {
		if snapshotName.MatchString(f.Name()) && !have[f.Name()+apiSuffix] {
			_ = writeFileIn(s.Dir, filepath.Join("edits", f.Name()+apiSuffix), []byte(api))
		}
	}
}

// CopyArchive reads the saved versions from before context compactions and
// transcript edits, oldest first. It reads no live model state, so copy
// mode can use it during a turn. The client merges these with its live log.
// Images are represented by a count, never by their data.
func (s *Session) CopyArchive() ([][]CopyBlock, error) {
	root, err := openDir(s.Dir, "edits")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	type snapshot struct {
		name          string
		turn, ordinal int
		kind          string
	}
	var snapshots []snapshot
	for _, f := range files {
		m := snapshotName.FindStringSubmatch(f.Name())
		if m != nil {
			turn, turnErr := strconv.Atoi(m[1])
			ordinal, ordinalErr := strconv.Atoi(m[3])
			if turnErr == nil && (m[3] == "" || ordinalErr == nil) {
				snapshots = append(snapshots, snapshot{f.Name(), turn, ordinal, m[2]})
			}
		}
	}
	if len(snapshots) == 0 {
		return nil, nil
	}
	slices.SortStableFunc(snapshots, func(a, b snapshot) int {
		if a.turn != b.turn {
			return cmp.Compare(a.turn, b.turn)
		}
		// The ordinal gives the order of compactions within a turn. A
		// transcript edit and compaction in that turn can overlap either way.
		// A handoff ends the turn's snapshots: the conversation it saves
		// includes everything a compaction of that turn left.
		if (a.kind == "handoff") != (b.kind == "handoff") {
			return cmp.Compare(btoi(a.kind == "handoff"), btoi(b.kind == "handoff"))
		}
		return cmp.Compare(a.ordinal, b.ordinal)
	})
	// One read of the tier, under its lock, for both client and key.
	tier := s.Tier()
	current, err := s.cfg.Client(tier)
	if err != nil {
		return nil, err
	}
	clients := map[string]llm.Client{wireFormat(s.cfg.Tiers[tier].API): current}
	var archive [][]CopyBlock
	var unreadable error
	for _, snap := range snapshots {
		var messages []json.RawMessage
		f, err := openRegular(root, snap.name)
		if err == nil {
			raw, readErr := io.ReadAll(f)
			f.Close()
			if err = readErr; err == nil {
				err = json.Unmarshal(raw, &messages)
			}
		}
		if err != nil {
			unreadable = fmt.Errorf("could not read all archived history: %w", err)
			continue
		}
		client := current
		if b, err := readIn(root, snap.name+apiSuffix); err == nil {
			api := strings.TrimSpace(string(b))
			if clients[api] == nil {
				c, err := llm.New(llm.Model{API: api})
				if err != nil {
					unreadable = fmt.Errorf("could not read all archived history: %w", err)
					continue
				}
				clients[api] = c
			}
			client = clients[api]
		}
		archive = append(archive, copyBlocks(client.History(messages)))
	}
	return archive, unreadable
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// readIn reads the regular file name in root.
func readIn(root *os.Root, name string) ([]byte, error) {
	f, err := openRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func copyBlocks(parts []llm.Part) []CopyBlock {
	var blocks []CopyBlock
	calls := map[string]int{}
	for _, p := range parts {
		block := CopyBlock{Kind: string(p.Kind)}
		text := p.Text
		switch p.Kind {
		case llm.PartText:
			block.Kind = "agent"
		case llm.PartUser:
			text = "> " + text
			if n := len(p.Images); n == 1 {
				text += "  [1 image]"
			} else if n > 1 {
				text += fmt.Sprintf("  [%d images]", n)
			}
		case llm.PartCall:
			text = "$ " + p.Call.Command
			if p.Call.Bad != "" {
				text = "$ " + p.Call.Bad
			}
			calls[p.Call.ID] = len(blocks)
		case llm.PartResult:
			text = strings.TrimRight(withoutFooter(text), " \t\r\n")
			if i, ok := calls[p.ID]; ok {
				if text != "" {
					if blocks[i].Command == "" {
						blocks[i].Command = blocks[i].Text
					}
					blocks[i].Fold = "output"
					blocks[i].Text += "\n" + text
				}
				continue
			}
			block.Fold = "output"
		case llm.PartThought:
			block.Fold = "thinking"
		case llm.PartNote:
			text = withoutFooter(text)
		}
		if text != "" {
			block.Text = text
			blocks = append(blocks, block)
		}
	}
	return blocks
}

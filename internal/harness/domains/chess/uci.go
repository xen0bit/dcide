package chess

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// grace is how long past its move time an engine may take before it counts
// as stuck.
const grace = 60 * time.Second

// UCI is a UCI engine at a binary, every option at its default, thinking
// movetime milliseconds a move. Each query starts the engine afresh, so a
// game leaves no process behind and keeps no hash table between moves.
type UCI struct {
	Binary   string
	Movetime int

	once sync.Once
	name string
}

// NewUCI is the engine at binary.
func NewUCI(binary string, movetime int) *UCI { return &UCI{Binary: binary, Movetime: movetime} }

// Name is the engine's own name, from its handshake.
func (u *UCI) Name() string {
	u.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if name, _, err := u.query(ctx, nil); err == nil {
			u.name = name
		}
	})
	return u.name
}

// Move is the engine's best move in fen.
func (u *UCI) Move(ctx context.Context, fen string) (string, error) {
	_, mv, err := u.query(ctx, []string{"position fen " + fen, fmt.Sprintf("go movetime %d", u.Movetime)})
	return mv, err
}

func (u *UCI) query(ctx context.Context, commands []string) (name, move string, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(u.Movetime)*time.Millisecond+grace)
	defer cancel()
	cmd := exec.CommandContext(ctx, u.Binary)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", err
	}
	if err := cmd.Start(); err != nil {
		return "", "", fmt.Errorf("cannot start %s: %w", u.Binary, err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	_, _ = io.WriteString(stdin, strings.Join(append([]string{"uci"}, commands...), "\n")+"\n")
	sc := bufio.NewScanner(stdout)
	searching := len(commands) > 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if n, ok := strings.CutPrefix(line, "id name "); ok {
			name = n
		}
		if !searching && line == "uciok" {
			_, _ = io.WriteString(stdin, "quit\n")
			return name, "", nil
		}
		if rest, ok := strings.CutPrefix(line, "bestmove "); ok && searching {
			_, _ = io.WriteString(stdin, "quit\n")
			f := strings.Fields(rest)
			if len(f) == 0 || f[0] == "(none)" {
				return name, "", errors.New(u.Binary + " found no move")
			}
			return name, f[0], nil
		}
	}
	if ctx.Err() != nil {
		return "", "", fmt.Errorf("%s gave no reply in %v", u.Binary, time.Duration(u.Movetime)*time.Millisecond+grace)
	}
	return "", "", fmt.Errorf("%s stopped before it replied", u.Binary)
}

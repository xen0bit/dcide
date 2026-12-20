// Package chess is the chess domain: the model plays a game against random
// legal moves, against a UCI engine such as Stockfish, or against itself.
// At each step it sees the board and picks one of the legal moves.
package chess

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/notnil/chess"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

// StandardStart is the position every standard game starts from.
const StandardStart = "rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1"

// Case is a game: whom the model plays, the side it plays, the random
// opponent's seed, the engine's think time, and the start position.
type Case struct {
	Domain   string `json:"domain,omitempty"`
	ID       string `json:"id"`
	Opponent string `json:"opponent,omitempty"`
	Side     string `json:"side,omitempty"`
	Seed     int    `json:"seed,omitempty"`
	Movetime int    `json:"movetime,omitempty"`
	Start    string `json:"start,omitempty"`
}

// Normalize fills in the defaults.
func (c *Case) Normalize() {
	if c.Opponent == "" {
		c.Opponent = "random"
	}
	if c.Side == "" {
		c.Side = "white"
	}
	if c.Movetime == 0 {
		c.Movetime = 1000
	}
	if c.Start == "" {
		c.Start = StandardStart
	}
}

// Check reports what is wrong with a case.
func (c Case) Check() error {
	if c.ID == "" {
		return errors.New("a game has an id")
	}
	switch c.Opponent {
	case "", "random", "stockfish", "self":
	default:
		return fmt.Errorf("the opponent is random, stockfish or self, not %q", c.Opponent)
	}
	switch c.Side {
	case "", "white", "black":
	default:
		return fmt.Errorf("the side is white or black, not %q", c.Side)
	}
	if c.Movetime < 0 {
		return errors.New("movetime is a positive number of milliseconds")
	}
	if c.Start != "" {
		if _, err := chess.FEN(c.Start); err != nil {
			return fmt.Errorf("start is not a valid FEN position: %w", err)
		}
	}
	return nil
}

// State is where a game is.
type State struct {
	You      string   `json:"you"`
	Opponent string   `json:"opponent"`
	Start    string   `json:"start"`
	Moves    []string `json:"moves"`
	SAN      []string `json:"san"`
	FEN      string   `json:"fen"`
	Status   string   `json:"status"`
	Check    bool     `json:"check"`
	Last     string   `json:"last"`
}

// Texts are the pick's texts and how many choices it shows.
type Texts struct {
	Instructions string `json:"instructions"`
	Resign       string `json:"resign"`
	Choices      int    `json:"choices"`
}

// DefaultTexts are switch's.
var DefaultTexts = Texts{
	Instructions: "Choose your next move. Win material, attack the opponent's king, and keep your own pieces safe.",
	Resign:       "Resign the game",
	Choices:      220,
}

// Limits: one step is one move of the model, and the game ends the run.
var Limits = harness.Limits{Steps: 200, WindowShare: 0.9}

// Shared is the domain as the loop needs it.
func Shared(t Texts) harness.Shared {
	content := harness.Object{}.With("instructions", t.Instructions).With("resign", t.Resign).With("choices", t.Choices).With("limits", Limits)
	def, _ := harness.DefinitionOf("chess", content)
	return harness.Shared{Name: "chess", Version: "0.6.0", Limits: Limits, Definition: &def}
}

// Resignation is the status of a state whose side to move resigned.
const Resignation = "resignation"

// Engine is a chess engine's move in a position, in UCI notation.
type Engine interface {
	Name() string
	Move(ctx context.Context, fen string) (string, error)
}

// Game is a case as the domain plays it.
type Game struct {
	Case
	Engine Engine
}

// GameAfter is the game after moves (UCI) from start.
func GameAfter(start string, moves []string) (*chess.Game, error) {
	opt, err := chess.FEN(start)
	if err != nil {
		return nil, err
	}
	g := chess.NewGame(opt)
	for _, m := range moves {
		mv, err := chess.UCINotation{}.Decode(g.Position(), m)
		if err != nil {
			return nil, fmt.Errorf("move %s: %w", m, err)
		}
		if err := g.Move(mv); err != nil {
			return nil, fmt.Errorf("move %s: %w", m, err)
		}
	}
	return g, nil
}

// BoardOf is a state's game: its moves from its start, so repetitions count.
func BoardOf(s State) (*chess.Game, error) { return GameAfter(s.Start, s.Moves) }

// StatusOf is whether the game goes on, and how it ended if not.
func StatusOf(g *chess.Game) string {
	switch g.Method() {
	case chess.Checkmate:
		return "checkmate"
	case chess.Stalemate:
		return "stalemate"
	case chess.FivefoldRepetition:
		return "threefold repetition"
	case chess.InsufficientMaterial:
		return "insufficient material"
	case chess.SeventyFiveMoveRule:
		return "fifty-move rule"
	}
	for _, m := range g.EligibleDraws() {
		if m == chess.ThreefoldRepetition {
			return "threefold repetition"
		}
	}
	for _, m := range g.EligibleDraws() {
		if m == chess.FiftyMoveRule {
			return "fifty-move rule"
		}
	}
	if len(g.ValidMoves()) == 0 {
		return "stalemate"
	}
	return "playing"
}

var pieceNames = map[chess.PieceType]string{
	chess.Pawn: "pawn", chess.Knight: "knight", chess.Bishop: "bishop",
	chess.Rook: "rook", chess.Queen: "queen", chess.King: "king",
}

var pieceValues = map[chess.PieceType]int{chess.Pawn: 1, chess.Knight: 3, chess.Bishop: 3, chess.Rook: 5, chess.Queen: 9}

func colorOf(side string) chess.Color {
	if side == "black" {
		return chess.Black
	}
	return chess.White
}

func nameOf(c chess.Color) string {
	if c == chess.Black {
		return "black"
	}
	return "white"
}

// Describe is the text the model reads for a move: its SAN, then in words
// what moves where and what it takes.
func Describe(pos *chess.Position, m *chess.Move) string {
	san := chess.AlgebraicNotation{}.Encode(pos, m)
	var details []string
	switch {
	case m.HasTag(chess.KingSideCastle):
		details = append(details, "castle kingside")
	case m.HasTag(chess.QueenSideCastle):
		details = append(details, "castle queenside")
	default:
		p := pos.Board().Piece(m.S1())
		details = append(details, fmt.Sprintf("%s %s to %s", pieceNames[p.Type()], m.S1(), m.S2()))
	}
	if m.HasTag(chess.EnPassant) {
		details = append(details, "takes the pawn")
	} else if m.HasTag(chess.Capture) {
		details = append(details, "takes the "+pieceNames[pos.Board().Piece(m.S2()).Type()])
	}
	if m.Promo() != chess.NoPieceType {
		details = append(details, "becomes a "+pieceNames[m.Promo()])
	}
	switch {
	case strings.HasSuffix(san, "#"):
		details = append(details, "checkmate")
	case strings.HasSuffix(san, "+"):
		details = append(details, "check")
	}
	return fmt.Sprintf("%s (%s)", san, strings.Join(details, ", "))
}

var statusTexts = map[string]string{
	"checkmate":             "Checkmate: the game is over.",
	"stalemate":             "Stalemate: the game is a draw.",
	"threefold repetition":  "The same position came up three times: the game is a draw.",
	"insufficient material": "Neither side can checkmate: the game is a draw.",
	"fifty-move rule":       "Fifty moves passed without a capture or a pawn move: the game is a draw.",
}

// UnitOf is a number from 0 up to 1 that depends only on text: an FNV-1a
// hash mixed by one mulberry32 step, as switch's chess example has it.
func UnitOf(text string) float64 {
	h := uint32(0x811c9dc5)
	for _, c := range utf16Units(text) {
		h ^= uint32(c)
		h *= 0x01000193
	}
	m := h + 0x6d2b79f5
	m = (m ^ (m >> 15)) * (m | 1)
	m ^= m + (m^(m>>7))*(m|61)
	return float64(m^(m>>14)) / 4294967296
}

func utf16Units(s string) []uint16 {
	var out []uint16
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			out = append(out, uint16(0xd800+(r>>10)), uint16(0xdc00+(r&0x3ff)))
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

// OpponentMove is a random legal move, the same for the same seed and moves.
func OpponentMove(g *chess.Game, seed int, moves []string) *chess.Move {
	legal := g.ValidMoves()
	if len(legal) == 0 {
		return nil
	}
	i := int(math.Floor(UnitOf(fmt.Sprintf("%d:%s", seed, strings.Join(moves, " "))) * float64(len(legal))))
	return legal[min(i, len(legal)-1)]
}

func (gm Game) reply(ctx context.Context, g *chess.Game, moves []string) (*chess.Move, error) {
	switch gm.Opponent {
	case "self":
		return nil, nil
	case "random":
		return OpponentMove(g, gm.Seed, moves), nil
	}
	if gm.Engine == nil {
		return nil, errors.New("the game plays Stockfish but has no engine")
	}
	uci, err := gm.Engine.Move(ctx, g.Position().String())
	if err != nil {
		return nil, err
	}
	m, err := chess.UCINotation{}.Decode(g.Position(), uci)
	if err != nil {
		return nil, fmt.Errorf("the engine played %q: %w", uci, err)
	}
	return m, nil
}

func (gm Game) opponentName() string {
	switch gm.Opponent {
	case "self":
		return "itself"
	case "random":
		return fmt.Sprintf("random legal moves, seed %d", gm.Seed)
	}
	name := "Stockfish"
	if gm.Engine != nil && gm.Engine.Name() != "" {
		name = gm.Engine.Name()
	}
	return fmt.Sprintf("%s, %g s a move", name, float64(gm.Movetime)/1000)
}

func (gm Game) you() string {
	if gm.Opponent == "self" {
		return "both"
	}
	return gm.Side
}

type played struct{ uci, san string }

func move(g *chess.Game, m *chess.Move) (played, error) {
	san := chess.AlgebraicNotation{}.Encode(g.Position(), m)
	uci := chess.UCINotation{}.Encode(g.Position(), m)
	return played{uci, san}, g.Move(m)
}

func stateAfter(s State, g *chess.Game, ps []played, last string) State {
	s.Moves = append([]string{}, s.Moves...)
	s.SAN = append([]string{}, s.SAN...)
	for _, p := range ps {
		s.Moves = append(s.Moves, p.uci)
		s.SAN = append(s.SAN, p.san)
	}
	s.FEN = g.Position().String()
	s.Status = StatusOf(g)
	s.Check = inCheck(g)
	s.Last = last
	return s
}

func inCheck(g *chess.Game) bool {
	ms := g.Moves()
	if len(ms) == 0 {
		return false
	}
	return ms[len(ms)-1].HasTag(chess.Check)
}

// Machine is one game.
type Machine struct {
	Game  Game
	Texts Texts
}

// Initial is the start position, after the opponent's first move when it
// is to move.
func (m *Machine) Initial(ctx context.Context) (State, error) {
	gm := m.Game
	g, err := GameAfter(gm.Start, nil)
	if err != nil {
		return State{}, err
	}
	waits := gm.Opponent == "self" || g.Position().Turn() == colorOf(gm.Side)
	var ps []played
	plays := "You play " + gm.Side + "."
	if gm.Opponent == "self" {
		plays = "You play both sides."
	}
	text := "The game starts. " + plays
	if !waits {
		mv, err := gm.reply(ctx, g, nil)
		if err != nil {
			return State{}, err
		}
		if mv != nil {
			p, err := move(g, mv)
			if err != nil {
				return State{}, err
			}
			ps = append(ps, p)
			text += " The opponent played " + p.san + "."
		}
	}
	before := State{You: gm.you(), Opponent: gm.opponentName(), Start: gm.Start, Moves: []string{}, SAN: []string{}, FEN: gm.Start, Status: "playing"}
	return stateAfter(before, g, ps, text), nil
}

func (m *Machine) picking() harness.Picking[State] {
	return harness.Picking[State]{Spec: harness.PickSpec[State]{
		Instructions: m.Texts.Instructions,
		Limit:        m.Texts.Choices,
		Choices:      func(s State) ([]harness.Choice, error) { return MovesIn(s, m.Texts.Resign) },
		Transition: func(ctx context.Context, s State, c harness.Choice) (State, error) {
			if c.Type == "resign" {
				return m.resigned(s)
			}
			var d struct {
				UCI string `json:"uci"`
			}
			_ = json.Unmarshal(c.Data, &d)
			return m.play(ctx, s, d.UCI)
		},
	}}
}

// MovesIn are the legal moves of the state's position and resigning; none
// once the game is over.
func MovesIn(s State, resign string) ([]harness.Choice, error) {
	if s.Status != "playing" {
		return nil, nil
	}
	g, err := BoardOf(s)
	if err != nil {
		return nil, err
	}
	if StatusOf(g) != "playing" {
		return nil, nil
	}
	pos := g.Position()
	var cs []harness.Choice
	for _, mv := range g.ValidMoves() {
		uci := chess.UCINotation{}.Encode(pos, mv)
		san := chess.AlgebraicNotation{}.Encode(pos, mv)
		cs = append(cs, harness.Choice{
			Type: "move", Key: fmt.Sprintf("move:%d:%s", len(s.Moves), uci), Text: Describe(pos, mv),
			Data: harness.RawOf(harness.Object{}.With("from", mv.S1().String()).With("to", mv.S2().String()).With("san", san).With("uci", uci)),
		})
	}
	return append(cs, harness.Choice{Type: "resign", Key: "resign", Text: resign, Priority: -1}), nil
}

func (m *Machine) mover(c chess.Color) string {
	if m.Game.Opponent != "self" {
		return "You"
	}
	if c == chess.White {
		return "White"
	}
	return "Black"
}

func (m *Machine) resigned(s State) (State, error) {
	g, err := BoardOf(s)
	if err != nil {
		return s, err
	}
	s.Status = Resignation
	s.Last = m.mover(g.Position().Turn()) + " resigned."
	return s, nil
}

func (m *Machine) play(ctx context.Context, s State, uci string) (State, error) {
	g, err := BoardOf(s)
	if err != nil {
		return s, err
	}
	who := m.mover(g.Position().Turn())
	mv, err := chess.UCINotation{}.Decode(g.Position(), uci)
	if err != nil {
		return s, err
	}
	ours, err := move(g, mv)
	if err != nil {
		return s, err
	}
	ps := []played{ours}
	text := []string{fmt.Sprintf("%s played %s.", who, ours.san)}
	if StatusOf(g) == "playing" {
		moves := append(append([]string{}, s.Moves...), ours.uci)
		r, err := m.Game.reply(ctx, g, moves)
		if err != nil {
			return s, err
		}
		if r != nil {
			theirs, err := move(g, r)
			if err != nil {
				return s, err
			}
			ps = append(ps, theirs)
			text = append(text, fmt.Sprintf("The opponent played %s.", theirs.san))
		}
	}
	if t := statusTexts[StatusOf(g)]; t != "" {
		text = append(text, t)
	}
	return stateAfter(s, g, ps, strings.Join(text, " ")), nil
}

// Questions are one pick of a move.
func (m *Machine) Questions(s State) (harness.Questions, error) { return m.picking().Questions(s) }

// Transition plays the picked move and the opponent's reply.
func (m *Machine) Transition(ctx context.Context, s State, a harness.Answers, _ *harness.Session) (State, error) {
	return m.picking().Transition(ctx, s, a)
}

const legend = "Capital letters are white pieces and small letters black pieces: K king, Q queen, R rook, B bishop, N knight, P pawn. A dot is an empty square."

// recent is how many of the latest moves stay when the game does not fit.
const recent = 20

// BoardRows is the board as text, rank 8 at the top, with the files below.
func BoardRows(g *chess.Game) []string {
	b := g.Position().Board()
	var rows []string
	for rank := 7; rank >= 0; rank-- {
		cells := make([]string, 8)
		for file := 0; file < 8; file++ {
			p := b.Piece(chess.Square(rank*8 + file))
			cells[file] = "."
			if p != chess.NoPiece {
				c := strings.ToLower(p.Type().String())
				if p.Color() == chess.White {
					c = strings.ToUpper(c)
				}
				cells[file] = c
			}
		}
		rows = append(rows, fmt.Sprintf("%d %s", rank+1, strings.Join(cells, " ")))
	}
	return append(rows, "  a b c d e f g h")
}

func pieces(g *chess.Game, c chess.Color) []string {
	b := g.Position().Board()
	out := []string{}
	for rank := 7; rank >= 0; rank-- {
		for file := 0; file < 8; file++ {
			sq := chess.Square(rank*8 + file)
			if p := b.Piece(sq); p != chess.NoPiece && p.Color() == c {
				out = append(out, strings.ToUpper(p.Type().String())+sq.String())
			}
		}
	}
	return out
}

// Numbered are the moves with their numbers, such as "1. e4", "e5".
func Numbered(start string, san []string) []string {
	fields := strings.Fields(start)
	blackFirst := len(fields) > 1 && fields[1] == "b"
	first := 1
	if len(fields) > 5 {
		_, _ = fmt.Sscanf(fields[5], "%d", &first)
	}
	out := make([]string, len(san))
	for i, m := range san {
		ply := i
		if blackFirst {
			ply++
		}
		n := first + ply/2
		switch {
		case ply%2 == 0:
			out[i] = fmt.Sprintf("%d. %s", n, m)
		case i == 0:
			out[i] = fmt.Sprintf("%d... %s", n, m)
		default:
			out[i] = m
		}
	}
	return out
}

// View is the position, with every earlier move when they fit, or else the
// latest ones after an ellipsis.
func (m *Machine) View(_ context.Context, s State, tokens int, cpt float64) (harness.View, error) {
	g, err := BoardOf(s)
	if err != nil {
		return harness.View{}, err
	}
	turn := g.Position().Turn()
	mine := colorOf(s.You)
	if s.You == "both" {
		mine = turn
	}
	moves := Numbered(s.Start, s.SAN)
	base := harness.Object{}.With("you", nameOf(mine)).With("to_move", nameOf(turn)).With("board", BoardRows(g)).
		With("legend", legend).With("your_pieces", pieces(g, mine)).With("opponent_pieces", pieces(g, mine.Other())).
		With("in_check", s.Check).With("last_step", s.Last).With("fen", g.Position().String())
	whole := base.With("moves", strings.Join(moves, " "))
	if harness.EstimateTokens(whole, cpt) <= tokens || len(moves) <= recent {
		return harness.View{State: whole}, nil
	}
	return harness.View{State: base.With("moves", "… "+strings.Join(moves[len(moves)-recent:], " "))}, nil
}

// Material is each side's points: pawn 1, knight and bishop 3, rook 5,
// queen 9.
func Material(g *chess.Game) map[string]int {
	sum := map[string]int{"white": 0, "black": 0}
	for _, p := range g.Position().Board().SquareMap() {
		sum[nameOf(p.Color())] += pieceValues[p.Type()]
	}
	return sum
}

// Outcome is how a game ended.
type Outcome struct {
	Result   string         `json:"result"`
	Reason   string         `json:"reason"`
	Moves    int            `json:"moves"`
	Material map[string]int `json:"material"`
	FEN      string         `json:"fen"`
}

// OutcomeOf is a game's outcome from the run's last state and ending.
func OutcomeOf(s State, ended harness.Ending) Outcome {
	g, err := BoardOf(s)
	if err != nil {
		return Outcome{Result: "unfinished", Reason: err.Error()}
	}
	turn := g.Position().Turn()
	var result, reason string
	switch {
	case s.Status == "playing":
		result, reason = "unfinished", string(ended)
	case s.You == "both":
		if s.Status == Resignation || s.Status == "checkmate" {
			result, reason = nameOf(turn.Other())+" wins", s.Status
		} else {
			result, reason = "draw", s.Status
		}
	case s.Status == Resignation:
		result, reason = "loss", s.Status
	case s.Status == "checkmate":
		result, reason = "win", s.Status
		if turn == colorOf(s.You) {
			result = "loss"
		}
	default:
		result, reason = "draw", s.Status
	}
	return Outcome{Result: result, Reason: reason, Moves: len(g.Moves()), Material: Material(g), FEN: g.Position().String()}
}

// PGN is the game in PGN, for a download.
func PGN(s State) string {
	g, err := BoardOf(s)
	if err != nil {
		return ""
	}
	return g.String()
}

// LoadCase reads a case folder's case.json.
func LoadCase(folder string) (Case, error) {
	b, err := os.ReadFile(filepath.Join(folder, "case.json"))
	if err != nil {
		return Case{}, err
	}
	var c Case
	if err := domains.StrictJSON(b, &c); err != nil {
		return Case{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	if err := c.Check(); err != nil {
		return Case{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	c.Normalize()
	return c, nil
}

// Domain is the chess domain; engine opens the engine for a Stockfish game.
func Domain(t Texts, engine func(movetime int) (Engine, error)) harness.Domain[State] {
	return harness.Domain[State]{
		Shared: Shared(t),
		CaseID: func(folder string) (string, error) {
			c, err := LoadCase(folder)
			return c.ID, err
		},
		Load: func(_ context.Context, folder string) (harness.Machine[State], error) {
			c, err := LoadCase(folder)
			if err != nil {
				return nil, err
			}
			g := Game{Case: c}
			if c.Opponent == "stockfish" {
				if g.Engine, err = engine(c.Movetime); err != nil {
					return nil, err
				}
			}
			return &Machine{Game: g, Texts: t}, nil
		},
		Outcome: func(r harness.RunResult[State]) any { return OutcomeOf(r.State, r.Ended) },
	}
}

//go:embed examples
var examples embed.FS

func init() {
	sub, _ := fs.Sub(examples, "examples")
	domains.Register(domains.Setup{
		Name:    "chess",
		Summary: "Play chess against random moves, a UCI engine such as Stockfish, or itself",
		Flags: []domains.Flag{{Name: "stockfish", Value: "binary", File: true,
			Usage: "the UCI engine of games against stockfish; $STOCKFISH when not given"}},
		New: func(flags map[string]string) (harness.Runner, error) {
			bin := flags["stockfish"]
			engine := func(movetime int) (Engine, error) {
				b := bin
				if b == "" {
					b = os.Getenv("STOCKFISH")
				}
				if b == "" {
					return nil, errors.New("the case plays Stockfish: set STOCKFISH, or --stockfish, to the path of its binary")
				}
				return NewUCI(b, movetime), nil
			}
			return harness.RunnerOf(Domain(DefaultTexts, engine)), nil
		},
		NewCase: func(id string) json.RawMessage {
			b, _ := json.MarshalIndent(Case{Domain: "chess", ID: id, Opponent: "random", Side: "white", Seed: 1}, "", "  ")
			return b
		},
		CheckCase: func(raw json.RawMessage) error {
			var c Case
			if err := domains.StrictJSON(raw, &c); err != nil {
				return err
			}
			return c.Check()
		},
		Examples: sub,
	})
}

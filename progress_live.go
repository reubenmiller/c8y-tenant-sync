package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-runewidth"
	"github.com/vbauerster/mpb/v8"
	"github.com/vbauerster/mpb/v8/decor"
	"golang.org/x/term"
)

// liveRefreshInterval is the time between two redraws of the live view
const liveRefreshInterval = 120 * time.Millisecond

// liveBarWidth is the width of the overall bar of the live view
const liveBarWidth = 32

// liveIndent is the indent of the lines of the live view
const liveIndent = "  "

// spinnerFrames are the frames of the spinner of a running target
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// liveView shows the progress of the targets as mpb bars at the bottom of
// the terminal (stderr): an overall bar, and a line per running target.
// While the bars are shown, the output which reaches the terminal goes
// through the mpb container (see writer), which prints it above the bars.
type liveView struct {
	// output is where the bars are drawn (stderr)
	output io.Writer
	// width is the width of the bars when output is not a terminal (0:
	// the default of mpb); on a terminal mpb uses its width
	width int
	// autoRefresh redraws the bars although output is not detected as a
	// terminal (tests, or the live view forced with --progress)
	autoRefresh bool
	// color draws the view in color (a terminal, and NO_COLOR is not set)
	color bool

	// mu guards progress: writers hold it for reading while they write
	// through the container, and a phase which ends holds it until its
	// bars are gone
	mu       sync.RWMutex
	progress *mpb.Progress
}

// newLiveView returns a live view which draws on output
func newLiveView(output io.Writer, width int, autoRefresh bool) *liveView {
	return &liveView{output: output, width: width, autoRefresh: autoRefresh}
}

// writer returns a writer to direct (stdout or stderr, on the terminal of
// the bars) which prints above the bars while they are shown, so they are
// never corrupted, and to direct otherwise
func (v *liveView) writer(direct io.Writer) io.Writer {
	if v == nil {
		return direct
	}
	return &liveWriter{view: v, direct: direct}
}

// liveWriter writes through the mpb container while the bars are shown
type liveWriter struct {
	view   *liveView
	direct io.Writer
}

// Write writes p above the bars, or to the direct writer without bars
func (w *liveWriter) Write(p []byte) (int, error) {
	w.view.mu.RLock()
	defer w.view.mu.RUnlock()
	if progress := w.view.progress; progress != nil {
		if n, err := progress.Write(p); err == nil {
			return n, nil
		}
	}
	return w.direct.Write(p)
}

// liveTheme colors the parts of the live view. Without color its
// functions return the text unchanged.
type liveTheme struct {
	bold, dim, accent, success, failure func(string) string
}

// theme returns the colors of the live view
func (v *liveView) theme() liveTheme {
	paint := func(code string) func(string) string {
		if !v.color {
			return func(s string) string { return s }
		}
		return func(s string) string {
			if s == "" {
				return s
			}
			return "\x1b[" + code + "m" + s + "\x1b[0m"
		}
	}
	return liveTheme{bold: paint("1"), dim: paint("2"), accent: paint("36"), success: paint("32"), failure: paint("31")}
}

// finalLine formats the line a phase or step leaves when it ends: indented
// like the bars, with its leading ✓ or ✗ in color
func (v *liveView) finalLine(line string) string {
	theme := v.theme()
	switch {
	case strings.HasPrefix(line, "✓"):
		line = theme.success("✓") + strings.TrimPrefix(line, "✓")
	case strings.HasPrefix(line, "✗"):
		line = theme.failure("✗") + strings.TrimPrefix(line, "✗")
	}
	return liveIndent + line + "\n"
}

// printDirect prints a line to the output of the bars (with no bars shown)
func (v *liveView) printDirect(line string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, _ = io.WriteString(v.output, line)
}

// livePhase is the mpb container which shows the targets of a phase
type livePhase struct {
	view     *liveView
	tracker  *progressTracker
	progress *mpb.Progress
	// overall is the bar of all targets (nil with a single target), and
	// spacer the blank line above the bars
	overall, spacer *mpb.Bar

	mu    sync.Mutex
	bars  map[*targetProgress]*mpb.Bar
	ended bool
}

// newContainer returns an mpb container which draws on the output of the
// live view
func (v *liveView) newContainer() *mpb.Progress {
	options := []mpb.ContainerOption{
		mpb.WithOutput(v.output),
		mpb.WithRefreshRate(liveRefreshInterval),
	}
	if v.width > 0 {
		options = append(options, mpb.WithWidth(v.width))
	}
	if v.autoRefresh {
		options = append(options, mpb.WithAutoRefresh())
	}
	return mpb.New(options...)
}

// step shows a spinner line with a title and the elapsed time while a step
// of the run which has no target bars runs, such as resolving the sources
// or creating the credentials of the targets. Output printed meanwhile
// appears above it. The returned function removes the line and, when
// summary is not empty, leaves "✓ <summary> in 2s" in its place; it is safe
// to call more than once. Without a live view (nil) nothing is shown.
func (v *liveView) step(title string) (done func(summary string)) {
	if v == nil {
		return func(string) {}
	}
	theme := v.theme()
	progress := v.newContainer()
	started := time.Now()
	spacer := progress.New(0, mpb.NopStyle(), mpb.BarRemoveOnComplete())
	bar := progress.New(0,
		mpb.NopStyle(),
		mpb.BarRemoveOnComplete(),
		mpb.PrependDecorators(
			decor.Name(liveIndent),
			decor.Meta(decor.Spinner(spinnerFrames, decor.WC{W: 1}), theme.accent),
			decor.Name("  "),
			decor.Name(title),
			decor.Name("  "),
			decor.Meta(decor.Any(func(decor.Statistics) string {
				return formatElapsed(time.Since(started))
			}), theme.dim),
		),
	)
	v.mu.Lock()
	v.progress = progress
	v.mu.Unlock()

	var once sync.Once
	return func(summary string) {
		once.Do(func() {
			bar.Abort(true)
			spacer.Abort(true)
			// Writers wait until the line is gone
			v.mu.Lock()
			progress.Wait()
			if v.progress == progress {
				v.progress = nil
			}
			v.mu.Unlock()
			if summary != "" {
				v.printDirect(v.finalLine("✓ " + summary + " in " + formatElapsed(time.Since(started))))
			}
		})
	}
}

// begin shows the bars of a phase: a blank line which separates them from
// the output above, the overall bar (with more than one target), and a
// line per running target
func (v *liveView) begin(tracker *progressTracker) *livePhase {
	theme := v.theme()
	progress := v.newContainer()
	phase := &livePhase{view: v, tracker: tracker, progress: progress, bars: map[*targetProgress]*mpb.Bar{}}
	phase.spacer = progress.New(0, mpb.NopStyle(), mpb.BarRemoveOnComplete())
	if tracker.total > 1 {
		started := time.Now()
		phase.overall = progress.New(int64(tracker.total),
			mpb.BarStyle().Lbound("").Rbound("").
				Filler("━").FillerMeta(theme.success).
				Tip("━").TipMeta(theme.success).
				Padding("─").PaddingMeta(theme.dim),
			mpb.BarWidth(liveBarWidth),
			mpb.BarRemoveOnComplete(),
			mpb.PrependDecorators(
				decor.Name(liveIndent),
				decor.Meta(decor.Name(cmp.Or(tracker.title, targetsPhaseTitle)), theme.bold),
				decor.Name("  "),
			),
			mpb.AppendDecorators(
				decor.Name("  "),
				decor.Meta(decor.CountersNoUnit("%d/%d"), theme.bold),
				decor.Meta(decor.Any(func(st decor.Statistics) string {
					if st.Total <= 0 {
						return ""
					}
					return fmt.Sprintf("  %3d%%", st.Current*100/st.Total)
				}), theme.dim),
				decor.Meta(decor.Any(func(decor.Statistics) string {
					if _, failed := tracker.counts(); failed > 0 {
						return fmt.Sprintf("  ✗ %d failed", failed)
					}
					return ""
				}), theme.failure),
				decor.Meta(decor.Any(func(decor.Statistics) string {
					return "  " + formatElapsed(time.Since(started))
				}), theme.dim),
			),
		)
	}
	v.mu.Lock()
	v.progress = progress
	v.mu.Unlock()
	return phase
}

// targetLayout is the layout of the target lines for a terminal width:
// how wide the section column is, and whether the section bar is shown.
// Every line of a frame has the same layout, so the columns never move.
type targetLayout struct {
	sectionWidth int
	sectionBar   bool
}

// sectionBarWidth is the width of the bar of the sections of a target
const sectionBarWidth = 10

// sectionNameWidth is the width of the section column on a wide terminal:
// the longest section name
var sectionNameWidth = func() int {
	width := len("starting")
	for _, section := range SectionOrder {
		width = max(width, runewidth.StringWidth(section))
	}
	return width
}()

// layoutFor returns the layout of the target lines for a terminal width
func layoutFor(width int) targetLayout {
	switch {
	case width >= 110:
		return targetLayout{sectionWidth: sectionNameWidth, sectionBar: true}
	case width >= 80:
		return targetLayout{sectionWidth: 18, sectionBar: true}
	default:
		return targetLayout{sectionWidth: 14}
	}
}

// fixed is the width of the parts of a target line other than its domain
// and ID: the indent, the spinner, the gaps, the section, the section bar,
// the counts and the elapsed time
func (l targetLayout) fixed() int {
	width := len(liveIndent) + 1 + 2 + 2 + 2 + l.sectionWidth + 2 + 6 + 7
	if l.sectionBar {
		width += sectionBarWidth
	}
	return width
}

// addTarget adds the line of a running target (nil-safe), e.g.
//
//	⠹  tedge-dev02.preprod.c8y.io  t297258648  software    ━━━━━━────   12/25    35s
//
// The domain (or company) leads, since it is what people recognize, then
// the tenant ID, the section running, a bar and the count of the target's
// sections, and the elapsed time. The domain gives way first when the line
// is too wide, so the section and the counts stay visible.
func (lp *livePhase) addTarget(p *targetProgress) {
	if lp == nil {
		return
	}
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.ended {
		return
	}
	theme := lp.view.theme()
	started := p.started
	primary, secondary := p.label, ""
	if p.detail != "" {
		primary, secondary = p.detail, p.label
	}
	// layout is set by the first decorator, which sees the full terminal
	// width; the decorators of a line run one after another
	var layout targetLayout
	bar := lp.progress.New(0,
		mpb.NopStyle(),
		mpb.BarRemoveOnComplete(),
		mpb.PrependDecorators(
			decor.Any(func(st decor.Statistics) string {
				layout = layoutFor(st.AvailableWidth)
				return liveIndent
			}),
			decor.Meta(decor.Spinner(spinnerFrames, decor.WC{W: 1}), theme.accent),
			decor.Name("  "),
			decor.Meta(decor.Any(func(st decor.Statistics) string {
				reserve := layout.fixed() + runewidth.StringWidth(secondary)
				width := max(st.AvailableWidth-reserve, 12)
				return runewidth.Truncate(primary, width, "…")
			}, decor.WCSyncSpaceR), theme.bold),
			decor.Name(" "),
			decor.Meta(decor.Name(secondary, decor.WCSyncSpaceR), theme.dim),
			decor.Name(" "),
			// A fixed width, so the bars and counts don't move when the
			// target moves on to a section with a longer or shorter name
			decor.Meta(decor.Any(func(decor.Statistics) string {
				name := runewidth.Truncate(sectionName(p.currentSection()), layout.sectionWidth, "…")
				return runewidth.FillRight(name, layout.sectionWidth)
			}), theme.accent),
			decor.Name("  "),
			decor.Meta(decor.Any(func(decor.Statistics) string {
				if !layout.sectionBar {
					return ""
				}
				filled, _ := sectionBar(p.currentSection())
				return filled
			}), theme.success),
			decor.Meta(decor.Any(func(decor.Statistics) string {
				if !layout.sectionBar {
					return ""
				}
				_, empty := sectionBar(p.currentSection())
				return empty
			}), theme.dim),
			decor.Any(func(decor.Statistics) string {
				return sectionCounts(p.currentSection())
			}, decor.WC{W: 6}),
			decor.Meta(decor.Any(func(decor.Statistics) string {
				return formatElapsed(time.Since(started))
			}, decor.WC{W: 7}), theme.dim),
		),
	)
	lp.bars[p] = bar
}

// sectionName is the name of the section running ("starting" before the
// first)
func sectionName(section sectionProgress) string {
	return cmp.Or(section.name, "starting")
}

// sectionBar returns the filled and the empty part of the bar of the
// sections of a target: the sections done before the one running
func sectionBar(section sectionProgress) (filled, empty string) {
	done := 0
	if section.count > 0 {
		done = (section.index - 1) * sectionBarWidth / section.count
	}
	done = min(max(done, 0), sectionBarWidth)
	return strings.Repeat("━", done), strings.Repeat("─", sectionBarWidth-done)
}

// sectionCounts is "k/n" (empty before the first section)
func sectionCounts(section sectionProgress) string {
	if section.count == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", section.index, section.count)
}

// finishTarget removes the line of a target and counts it (nil-safe)
func (lp *livePhase) finishTarget(p *targetProgress, err error) {
	if lp == nil {
		return
	}
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.ended {
		return
	}
	if bar := lp.bars[p]; bar != nil {
		delete(lp.bars, p)
		if err != nil {
			bar.Abort(true)
		} else {
			bar.SetTotal(-1, true)
		}
	}
	if lp.overall != nil {
		lp.overall.Increment()
	}
}

// end removes all bars and waits until mpb is done, so nothing is left
// half drawn; the output then goes straight to the terminal again. It is
// safe to call more than once.
func (lp *livePhase) end() {
	if lp == nil {
		return
	}
	lp.mu.Lock()
	if lp.ended {
		lp.mu.Unlock()
		return
	}
	lp.ended = true
	for p, bar := range lp.bars {
		bar.Abort(true)
		delete(lp.bars, p)
	}
	if lp.overall != nil {
		lp.overall.Abort(true)
	}
	lp.spacer.Abort(true)
	lp.mu.Unlock()

	// Writers wait until the bars are gone
	v := lp.view
	v.mu.Lock()
	defer v.mu.Unlock()
	lp.progress.Wait()
	if v.progress == lp.progress {
		v.progress = nil
	}
}

// terminalLiveView is the live view of a run on the terminal
type terminalLiveView struct {
	view *liveView
	// stdout and stderr are the original streams, and stdoutShared is set
	// when stdout is a terminal too (the output goes through the bars)
	stdout, stderr *os.File
	stdoutShared   bool
}

// newTerminalLiveView returns the live view of a run which draws on stderr
// (nil with plain output)
func newTerminalLiveView(mode ProgressMode, stdout, stderr *os.File) *terminalLiveView {
	if mode != ProgressLive {
		return nil
	}
	tty := term.IsTerminal(int(stderr.Fd()))
	width := 0
	if !tty {
		// Forced: mpb can't read the width of something else than a
		// terminal
		width = 80
	}
	return &terminalLiveView{
		view:         &liveView{output: stderr, width: width, autoRefresh: !tty, color: tty && os.Getenv("NO_COLOR") == ""},
		stdout:       stdout,
		stderr:       stderr,
		stdoutShared: term.IsTerminal(int(stdout.Fd())),
	}
}

// terminalWriter is where the masked output of the original stream goes:
// through the bars for stderr, and for stdout when it is a terminal too
// (nil-safe: the original itself)
func (t *terminalLiveView) terminalWriter(original *os.File) io.Writer {
	if t == nil {
		return original
	}
	if original == t.stderr || (original == t.stdout && t.stdoutShared) {
		return t.view.writer(original)
	}
	return original
}

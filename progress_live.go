package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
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
const liveBarWidth = 24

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
	// overall is the bar of all targets (nil with a single target)
	overall *mpb.Bar

	mu    sync.Mutex
	bars  map[*targetProgress]*mpb.Bar
	ended bool
}

// begin shows the bars of a phase
func (v *liveView) begin(tracker *progressTracker) *livePhase {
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
	progress := mpb.New(options...)
	phase := &livePhase{view: v, tracker: tracker, progress: progress, bars: map[*targetProgress]*mpb.Bar{}}
	if tracker.total > 1 {
		started := time.Now()
		phase.overall = progress.New(int64(tracker.total),
			mpb.BarStyle().Lbound("").Filler("█").Tip("█").Padding("░").Rbound(""),
			mpb.BarWidth(liveBarWidth),
			mpb.BarRemoveOnComplete(),
			mpb.PrependDecorators(decor.Name(cmp.Or(tracker.title, "Tenants"), decor.WC{C: decor.DextraSpace})),
			mpb.AppendDecorators(
				decor.CountersNoUnit("%d/%d", decor.WC{W: 7}),
				decor.Any(func(decor.Statistics) string {
					if _, failed := tracker.counts(); failed > 0 {
						return fmt.Sprintf("  ✗ %d", failed)
					}
					return ""
				}),
				decor.Any(func(decor.Statistics) string {
					return "  ⏱ " + formatElapsed(time.Since(started))
				}),
			),
		)
	}
	v.mu.Lock()
	v.progress = progress
	v.mu.Unlock()
	return phase
}

// targetLineReserve is the width kept free for the section, the counts and
// the elapsed time of a target line when its name is truncated
const targetLineReserve = 3 + 2 + 2 + 2 + 6

// addTarget adds the line of a running target (nil-safe)
func (lp *livePhase) addTarget(p *targetProgress) {
	if lp == nil {
		return
	}
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.ended {
		return
	}
	started := p.started
	bar := lp.progress.New(0,
		mpb.SpinnerStyle(spinnerFrames...),
		mpb.BarWidth(1),
		mpb.BarRemoveOnComplete(),
		mpb.AppendDecorators(
			// The name gives way first, so the section and the counts
			// stay visible
			decor.Any(func(st decor.Statistics) string {
				section := p.currentSection()
				reserve := targetLineReserve + runewidth.StringWidth(section.name) + runewidth.StringWidth(sectionCounts(section))
				width := max(st.AvailableWidth-reserve, 8)
				return runewidth.Truncate(p.name(), width, "…")
			}, decor.WCSyncSpaceR),
			decor.Any(func(decor.Statistics) string {
				return cmp.Or(p.currentSection().name, "starting")
			}, decor.WCSyncSpaceR),
			decor.Any(func(decor.Statistics) string {
				return sectionCounts(p.currentSection())
			}, decor.WCSyncSpaceR),
			decor.Any(func(decor.Statistics) string {
				return formatElapsed(time.Since(started))
			}, decor.WC{W: 5}),
		),
	)
	lp.bars[p] = bar
}

// sectionCounts is "k/n sections" (empty before the first section)
func sectionCounts(section sectionProgress) string {
	if section.count == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d sections", section.index, section.count)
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
		view:         newLiveView(stderr, width, !tty),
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

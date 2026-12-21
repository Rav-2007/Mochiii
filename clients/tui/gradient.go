package tui

import (
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// THE EDGE OF THE PROMPT RUNS FROM PINK TO BLUE (owner, 2026-12-20, the picture
// promptbox.go describes): the lotus's pink, through lilac, to the blue of the
// answers.
//
// A terminal with fewer colours gets the nearest ones it has, and one with none
// the same characters plain: Lip Gloss does both.

// gradientStops are the colours passed through, evenly spaced.
var gradientStops = [...][3]float64{{255, 107, 181}, {167, 139, 250}, {95, 175, 255}}

// gradientSteps is the most colours one line is drawn with. Each is an escape
// sequence in every frame, and past this the eye sees no difference.
const gradientSteps = 32

// gradientAt is the colour at t, from 0 (pink) to 1 (blue).
func gradientAt(t float64) lipgloss.Color {
	t = min(max(t, 0), 1) * float64(len(gradientStops)-1)
	i := min(int(t), len(gradientStops)-2)
	t -= float64(i)
	const hex = "0123456789abcdef"
	out := []byte{'#'}
	for c := range 3 {
		v := int(gradientStops[i][c] + (gradientStops[i+1][c]-gradientStops[i][c])*t + 0.5)
		out = append(out, hex[v>>4], hex[v&15])
	}
	return lipgloss.Color(out)
}

// paintGradient colours text, whose characters are one column each, as the part
// of a line total columns wide that starts at column from.
func paintGradient(text string, from, total int) string {
	rs := []rune(text)
	step := max((total+gradientSteps-1)/gradientSteps, 1)
	var b strings.Builder
	for i := 0; i < len(rs); {
		col := from + i
		n := min(step-col%step, len(rs)-i)
		at := float64(col-col%step) / float64(max(total-step, 1))
		b.WriteString(lipgloss.NewStyle().Foreground(gradientAt(at)).Render(string(rs[i : i+n])))
		i += n
	}
	return b.String()
}

// boxEdge is the top or the bottom of a box w columns wide, with label near its
// right end -- or without it, when there is none or it does not fit.
//
// The plain edges are kept once drawn: they are in every frame, of a whole
// session that has one or two widths, and a frame is drawn for every token.
func boxEdge(w int, top, quiet bool, label string) string {
	left, right := "╭", "╮"
	if !top {
		left, right = "╰", "╯"
	}
	if label != "" {
		label = " " + label + " "
		const after = 2 // of the edge to the right of the label, and the corner
		if before := w - lipgloss.Width(label) - after - 2; before >= 2 {
			tail := strings.Repeat(promptRule, after) + right
			return paintEdge(left+strings.Repeat(promptRule, before), 0, w, quiet) + helpStyle.Render(label) +
				paintEdge(tail, w-after-1, w, quiet)
		}
	}
	key := edgeKey{w, top, quiet, lipgloss.ColorProfile()}
	edgeCache.Lock()
	defer edgeCache.Unlock()
	if line, ok := edgeCache.lines[key]; ok {
		return line
	}
	line := paintEdge(left+strings.Repeat(promptRule, max(w-2, 0))+right, 0, w, quiet)
	if edgeCache.lines == nil || len(edgeCache.lines) >= edgeCacheMax {
		edgeCache.lines = map[edgeKey]string{} // a window dragged through many widths
	}
	edgeCache.lines[key] = line
	return line
}

func paintEdge(text string, from, total int, quiet bool) string {
	if quiet {
		return promptEdgeStyle.Render(text)
	}
	return paintGradient(text, from, total)
}

// boxSides are the two sides of a box's row.
func boxSides(quiet bool) (left, right string) {
	return paintEdge(promptSide, 0, 2, quiet), paintEdge(promptSide, 1, 2, quiet)
}

type edgeKey struct {
	w          int
	top, quiet bool
	profile    termenv.Profile
}

const edgeCacheMax = 64

// edgeCache is shared by every model; the tests run them side by side.
var edgeCache struct {
	sync.Mutex
	lines map[edgeKey]string
}

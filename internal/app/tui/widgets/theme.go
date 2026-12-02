package widgets

import (
	"fmt"
	"image/color"
	"math"
	"os"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// AdaptiveColor picks a Light or Dark color based on the detected terminal
// background. It implements color.Color (resolving at render time against the
// global background mode), so it drops into lipgloss styles directly — it
// replaces the lipgloss.AdaptiveColor that v1 provided and v2 removed.
type AdaptiveColor struct {
	Light, Dark string
}

// RGBA implements color.Color by resolving to the Light or Dark variant.
func (a AdaptiveColor) RGBA() (r, g, b, alpha uint32) {
	hex := a.Light
	if IsDarkBackground() {
		hex = a.Dark
	}
	if lipgloss.Writer.Profile == colorprofile.ANSI256 {
		return neutral256(hex).RGBA()
	}
	return lipgloss.Color(hex).RGBA()
}

// Hex is the "#RRGGBB" the color resolves to right now, for renderers such as
// glamour that take a string rather than a color.Color.
func (a AdaptiveColor) Hex() string {
	r, g, b, _ := a.RGBA()
	return fmt.Sprintf("#%02X%02X%02X", r>>8, g>>8, b>>8)
}

var neutral256Cache sync.Map

// neutral256 keeps the theme's slate neutrals gray on 256-color terminals.
// The xterm palette has no slate, so nearest-color downsampling turns body
// text such as #1F2937 into navy (17) and #64748B into teal (66). A blue-hued,
// low-chroma color becomes the gray of equal OKLab lightness instead; tinted
// backgrounds of other hues and saturated accents pass through unchanged.
func neutral256(hex string) color.Color {
	if c, ok := neutral256Cache.Load(hex); ok {
		return c.(color.Color)
	}
	c := lipgloss.Color(hex)
	r, g, b, _ := c.RGBA()
	lr, lg, lb := srgbToLinear(r), srgbToLinear(g), srgbToLinear(b)
	l := math.Cbrt(0.4122214708*lr + 0.5363325363*lg + 0.0514459929*lb)
	m := math.Cbrt(0.2119034982*lr + 0.6806995451*lg + 0.1073969566*lb)
	s := math.Cbrt(0.0883024619*lr + 0.2817188376*lg + 0.6299787005*lb)
	okL := 0.2104542553*l + 0.7936177850*m - 0.0040720468*s
	okA := 1.9779984951*l - 2.4285922050*m + 0.4505937099*s
	okB := 0.0259040371*l + 0.7827717662*m - 0.8086757660*s
	hue := math.Mod(math.Atan2(okB, okA)*180/math.Pi+360, 360)
	if math.Hypot(okA, okB) < 0.06 && hue >= 200 && hue <= 290 {
		v := linearToSRGB(okL * okL * okL)
		c = color.RGBA{R: v, G: v, B: v, A: 0xff}
	}
	neutral256Cache.Store(hex, c)
	return c
}

func srgbToLinear(v uint32) float64 {
	c := float64(v>>8) / 255
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func linearToSRGB(c float64) uint8 {
	if c <= 0.0031308 {
		c *= 12.92
	} else {
		c = 1.055*math.Pow(c, 1/2.4) - 0.055
	}
	return uint8(math.Round(math.Max(0, math.Min(1, c)) * 255))
}

type Theme struct {
	Muted     AdaptiveColor
	Accent    AdaptiveColor
	Primary   AdaptiveColor
	AI        AdaptiveColor
	Separator AdaptiveColor

	// Focus is the brand accent for the star, input prompt, and selection
	// indicators. Keep it separate from semantic status colors.
	Focus AdaptiveColor

	Text         AdaptiveColor
	TextDim      AdaptiveColor
	TextBright   AdaptiveColor
	TextDisabled AdaptiveColor

	Success   AdaptiveColor
	Error     AdaptiveColor
	Warning   AdaptiveColor
	SuccessBg AdaptiveColor
	ErrorBg   AdaptiveColor

	// The *BgStrong pair marks the changed span inside a diff row — a step
	// more saturated than SuccessBg/ErrorBg so the eye lands on the words
	// that actually changed within an added/removed line.
	SuccessBgStrong AdaptiveColor
	ErrorBgStrong   AdaptiveColor

	// Yolo tints the unrestricted-mode indicator. It is deliberately not
	// Error: YOLO mode is a choice the user made, not something that went
	// wrong, and violet keeps red meaning "failure".
	Yolo AdaptiveColor

	Border     AdaptiveColor
	Background AdaptiveColor
	// CommandBg separates shell input from output without painting the terminal.
	CommandBg AdaptiveColor
}

var CurrentTheme = Theme{
	Muted:     AdaptiveColor{Dark: "#9AAEC4", Light: "#64748B"},
	Accent:    AdaptiveColor{Dark: "#8BB8FF", Light: "#475569"},
	Primary:   AdaptiveColor{Dark: "#D8E2F0", Light: "#334155"},
	AI:        AdaptiveColor{Dark: "#9AAEC4", Light: "#57606A"},
	Separator: AdaptiveColor{Dark: "#30445E", Light: "#CFD8E3"},

	Focus: AdaptiveColor{Dark: "#80A8F1", Light: "#305C9F"},

	Text:         AdaptiveColor{Dark: "#D8E2F0", Light: "#1F2937"},
	TextDim:      AdaptiveColor{Dark: "#9AAEC4", Light: "#57606A"},
	TextBright:   AdaptiveColor{Dark: "#EDF3FA", Light: "#111827"},
	TextDisabled: AdaptiveColor{Dark: "#64748B", Light: "#8A96A5"},

	Success:   AdaptiveColor{Dark: "#86D9A3", Light: "#15803D"},
	Error:     AdaptiveColor{Dark: "#F59B9B", Light: "#B91C1C"},
	Warning:   AdaptiveColor{Dark: "#E8BD70", Light: "#9A6700"},
	SuccessBg: AdaptiveColor{Dark: "#14291F", Light: "#EEF9F0"},
	ErrorBg:   AdaptiveColor{Dark: "#2E1D26", Light: "#FFF0F0"},

	SuccessBgStrong: AdaptiveColor{Dark: "#2F5D3E", Light: "#A7F3D0"},
	ErrorBgStrong:   AdaptiveColor{Dark: "#5E2A2A", Light: "#FCB5B5"},

	Yolo: AdaptiveColor{Dark: "#C4B5FD", Light: "#6D28D9"},

	Border:     AdaptiveColor{Dark: "#30445E", Light: "#CFD8E3"},
	Background: AdaptiveColor{Dark: "#0D1526", Light: "#FAFBFC"},
	CommandBg:  AdaptiveColor{Dark: "#142035", Light: "#F1F5F9"},
}

// darkModeVal caches the resolved background mode. It defaults to dark and is
// updated by InitTheme. IsDarkBackground stays cheap (it is consulted for every
// styled color), so it never performs a live terminal query — that happens once
// in InitTheme for the "auto" theme.
var darkModeVal = true

func InitTheme(t string) {
	switch t {
	case "light":
		darkModeVal = false
	case "dark":
		darkModeVal = true
	case "auto":
		darkModeVal = detectDarkBackground()
	default:
		return
	}
}

// detectDarkBackground queries the terminal for its background color. lipgloss
// v2 dropped the global SetHasDarkBackground/HasDarkBackground accessors in
// favor of an explicit query; default to dark if the terminal doesn't answer.
func detectDarkBackground() bool {
	return lipgloss.HasDarkBackground(os.Stdin, os.Stdout)
}

// ResolveTheme ensures a theme is configured.
// If configuredTheme is empty, it opens the interactive selector.
// Returns true if the user quit the selector without choosing.
func ResolveTheme(configuredTheme string, saveTheme func(string) error) (userQuit bool, err error) {
	if configuredTheme == "" {
		chosen, err := RunThemeSelector()
		if err != nil {
			return false, fmt.Errorf("theme selection failed: %w", err)
		}
		if chosen == "" {
			return true, nil
		}
		configuredTheme = chosen
		_ = saveTheme(configuredTheme)
	}
	InitTheme(configuredTheme)
	return false, nil
}

func IsDarkBackground() bool {
	return darkModeVal
}

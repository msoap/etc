package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

const (
	bold   = "1"
	dim    = "2"
	red    = "31"
	green  = "32"
	yellow = "33"
)

const (
	groupWidth = 7
	labelWidth = 13
	valueWidth = 6
	barWidth   = 20
)

// clearScreen moves the cursor to the top left corner and clears the screen, but not the scrollback.
const clearScreen = "\x1b[H\x1b[2J"

// supportsColor reports whether f is a terminal that should get colors.
func supportsColor(f *os.File) bool {
	return os.Getenv("NO_COLOR") == "" && supportsANSI(f)
}

// supportsANSI reports whether f is a terminal that understands control sequences.
func supportsANSI(f *os.File) bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// render lays the status out in columns: group, label, right-aligned value, unit.
// The battery row has no label: its value comes first, followed by the bar.
func render(s status, color bool) string {
	var out strings.Builder
	paint := func(style, text string) string {
		if !color {
			return text
		}
		return "\x1b[" + style + "m" + text + "\x1b[0m"
	}
	// Text is padded before painting, because color codes would count towards the width.
	row := func(group, label, value, unit, note string) {
		line := "  " + paint(bold, fmt.Sprintf("%-*s", groupWidth, group)) +
			"  " + fmt.Sprintf("%-*s", labelWidth, label) +
			"  " + paint(bold, fmt.Sprintf("%*s", valueWidth, value))
		if unit != "" {
			line += " " + paint(dim, unit)
		}
		if note != "" {
			line += "  " + note
		}
		out.WriteString(line + "\n")
	}

	level := green
	switch {
	case s.SOCPercent < 20:
		level = red
	case s.SOCPercent < 50:
		level = yellow
	}
	state := "idle"
	switch {
	case s.Current > 0:
		state = "charging"
	case s.Current < 0:
		state = "discharging"
	}
	filled := (min(s.SOCPercent, 100)*barWidth + 50) / 100
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)

	title := "E-bike battery"
	if s.Hardware != "" {
		title += " " + s.Hardware
	}
	out.WriteString("  " + paint(bold, title) + "\n\n")
	fmt.Fprintf(&out, "  %s  %s %s  %s  %s\n", paint(bold, fmt.Sprintf("%-*s", groupWidth, "Battery")),
		paint(bold, fmt.Sprintf("%3d", s.SOCPercent)), paint(dim, "%"), paint(level, bar), state)

	row("", "Voltage", fmt.Sprintf("%.2f", s.Voltage), "V", "")
	row("", "Current", fmt.Sprintf("%.2f", s.Current), "A", "")
	row("", "Power", fmt.Sprintf("%.1f", s.Power), "W", "")
	row("", "Capacity", fmt.Sprintf("%.2f", s.RemainingAh), "Ah", paint(dim, fmt.Sprintf("of %.2f Ah", s.NominalAh)))
	row("", "Cycles", fmt.Sprint(s.Cycles), "", "")
	if s.Produced != "" {
		row("", "Produced", s.Produced, "", "")
	}

	out.WriteString("\n")
	row("MOS", "Charge", onOff(s.ChargeMOS), "", "")
	row("", "Discharge", onOff(s.DischargeMOS), "", "")

	group := "Temp"
	for i, t := range s.Temperatures {
		if group != "" {
			out.WriteString("\n")
		}
		row(group, fmt.Sprintf("T%d", i+1), fmt.Sprintf("%.1f", t), "°C", "")
		group = ""
	}

	out.WriteString("\n")
	row("Cells", "Highest", fmt.Sprintf("%.3f", s.CellHigh), "V", "")
	row("", "Lowest", fmt.Sprintf("%.3f", s.CellLow), "V", "")
	row("", "Difference", fmt.Sprintf("%.3f", s.CellDiff), "V", "")
	out.WriteString("\n")
	for i, v := range s.Cells {
		var notes []string
		if s.CellDiff > 0 && v == s.CellHigh {
			notes = append(notes, "highest")
		}
		if s.CellDiff > 0 && v == s.CellLow {
			notes = append(notes, "lowest")
		}
		if slices.Contains(s.Balancing, i+1) {
			notes = append(notes, "balancing")
		}
		note := strings.Join(notes, ", ")
		if note != "" {
			note = paint(dim, note)
		}
		row("", fmt.Sprintf("Cell %d", i+1), fmt.Sprintf("%.3f", v), "V", note)
	}

	out.WriteString("\n")
	group, style, names := "Alarms", red, s.Protections
	if len(names) == 0 {
		style, names = dim, []string{"none"}
	}
	for _, name := range names {
		out.WriteString("  " + paint(bold, fmt.Sprintf("%-*s", groupWidth, group)) + "  " + paint(style, name) + "\n")
		group = ""
	}
	out.WriteString("\n")
	return out.String()
}

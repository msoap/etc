package main

import (
	"fmt"
	"os"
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
	labelWidth = 12 // fits "Register 100"
	valueWidth = 6
	barWidth   = 20
)

// minVoltage is the lowest input voltage shown as is. Stations report
// a few tenths of a volt with nothing connected, which is shown as 0.
const minVoltage = 0.5

// supportsColor reports whether f is a terminal that should get colors.
func supportsColor(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// render lays the status out in columns: group, label, right-aligned value, unit.
// The battery row has no label: its value comes first, followed by the bar.
func render(s status, verbose, color bool) string {
	var out strings.Builder
	paint := func(style, text string) string {
		if !color {
			return text
		}
		return "\x1b[" + style + "m" + text + "\x1b[0m"
	}
	// Text is padded before painting, because color codes would count towards the width.
	row := func(group, label, value, unit, note string) {
		style := bold
		if value == "0" || value == "0.0" {
			style = dim
		}
		line := "  " + paint(bold, fmt.Sprintf("%-*s", groupWidth, group)) +
			"  " + fmt.Sprintf("%-*s", labelWidth, label) +
			"  " + paint(style, fmt.Sprintf("%*s", valueWidth, value))
		if unit != "" {
			line += " " + paint(dim, unit)
		}
		if note != "" {
			line += "  " + paint(dim, note)
		}
		out.WriteString(line + "\n")
	}
	watts := func(group, label string, w uint32) { row(group, label, fmt.Sprint(w), "W", "") }
	input := func(group, label string, w uint32, v *float64) {
		note := ""
		if v != nil {
			volts := *v
			if volts < minVoltage {
				volts = 0
			}
			note = fmt.Sprintf("%5.1f V", volts)
		}
		row(group, label, fmt.Sprint(w), "W", note)
	}
	hours := func(group, label string, h float64) {
		row(group, label, fmt.Sprintf("%.1f", h), "h", "")
	}

	level := green
	switch {
	case s.SOCPercent < 20:
		level = red
	case s.SOCPercent < 50:
		level = yellow
	}
	filled := (min(int(s.SOCPercent), 100)*barWidth + 50) / 100
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)
	model := s.Model
	if model == "" {
		model = "(unknown model)"
	}
	out.WriteString("  " + paint(bold, "Bluetti "+model) + "\n\n")
	fmt.Fprintf(&out, "  %s  %s %s  %s  %s\n", paint(bold, fmt.Sprintf("%-*s", groupWidth, "Battery")),
		paint(bold, fmt.Sprintf("%3d", s.SOCPercent)), paint(dim, "%"), paint(level, bar), s.BatteryStatus)

	out.WriteString("\n")
	input("Input", "Grid", s.ACInW, s.ACInV)
	input("", "DC / solar", s.DCInW, s.DCInV)
	out.WriteString("\n")
	watts("Output", "AC", s.ACOutW)
	watts("", "DC", s.DCOutW)

	// Only the time that applies now; none when the battery is idle or floating.
	switch s.BatteryStatus {
	case batteryCharging:
		out.WriteString("\n")
		hours("Time", "To full", s.HoursToFull)
	case batteryDischarging:
		out.WriteString("\n")
		hours("Time", "To empty", s.HoursToEmpty)
	case batteryUnknown:
		out.WriteString("\n")
		hours("Time", "To full", s.HoursToFull)
		hours("", "To empty", s.HoursToEmpty)
	}

	if verbose {
		out.WriteString("\n")
		group := "Raw"
		for _, r := range rawRegisters {
			row(group, fmt.Sprintf("Register %d", r), fmt.Sprint(s.Raw[r]), "", "")
			group = ""
		}
	}
	out.WriteString("\n")
	return out.String()
}

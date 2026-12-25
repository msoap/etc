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
	labelWidth = 13 // fits "Register 6003"
	valueWidth = 6
	barWidth   = 20
)

// minVoltage is the lowest input voltage shown as is. Stations report
// a few tenths of a volt with nothing connected, which is shown as 0.
const minVoltage = 0.5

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
	// text is a row with words in place of the value and the unit.
	text := func(group, label, value string) {
		out.WriteString("  " + paint(bold, fmt.Sprintf("%-*s", groupWidth, group)) +
			"  " + fmt.Sprintf("%-*s", labelWidth, label) + "  " + value + "\n")
	}
	input := func(group, label string, w uint32, v, a, hz *float64) {
		var notes []string
		if v != nil {
			volts := *v
			if volts < minVoltage {
				volts = 0
			}
			notes = append(notes, fmt.Sprintf("%5.1f V", volts))
		}
		if a != nil && w > 0 {
			notes = append(notes, fmt.Sprintf("%4.1f A", *a))
		}
		if hz != nil && w > 0 {
			notes = append(notes, fmt.Sprintf("%.1f Hz", *hz))
		}
		row(group, label, fmt.Sprint(w), "W", strings.Join(notes, "  "))
	}
	output := func(group, label string, w uint32, on *bool, v, hz *float64) {
		var notes []string
		if on != nil {
			notes = append(notes, fmt.Sprintf("%-3s", onOff(*on)))
		}
		if v != nil {
			notes = append(notes, fmt.Sprintf("%5.1f V", *v))
		}
		if hz != nil {
			notes = append(notes, fmt.Sprintf("%.1f Hz", *hz))
		}
		row(group, label, fmt.Sprint(w), "W", strings.TrimRight(strings.Join(notes, "  "), " "))
	}
	decimal := func(group, label string, v float64, unit string) {
		row(group, label, fmt.Sprintf("%.1f", v), unit, "")
	}
	hours := func(group, label string, h float64) { decimal(group, label, h, "h") }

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

	decimal("", "Voltage", s.BatteryV, "V")
	decimal("", "Current", s.BatteryA, "A")
	if s.BatteryTempC != nil {
		row("", "Temperature", fmt.Sprint(*s.BatteryTempC), "°C", "")
	}
	if s.HealthPercent != 0 {
		row("", "Health", fmt.Sprint(s.HealthPercent), "%", "")
	}
	if s.BatteryCycles != nil {
		row("", "Cycles", fmt.Sprint(*s.BatteryCycles), "", "")
	}
	if s.ChargingMode != "" {
		text("", "Charge mode", s.ChargingMode)
	}

	out.WriteString("\n")
	input("Input", "Grid", s.ACInW, s.ACInV, s.ACInA, s.ACInHz)
	input("", "DC / solar", s.DCInW, s.DCInV, s.DCInA, nil)
	out.WriteString("\n")
	output("Output", "AC", s.ACOutW, s.ACOutOn, s.ACOutV, s.ACOutHz)
	output("", "DC", s.DCOutW, s.DCOutOn, nil, nil)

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
		if e := s.EnergyKWh; e != nil {
			group := "Energy"
			for _, total := range []struct {
				label string
				kWh   float64
			}{{"From grid", e.ACIn}, {"From solar", e.DCIn}, {"AC output", e.ACOut}, {"DC output", e.DCOut}} {
				if total.kWh == 0 {
					continue // some stations don't count all of them
				}
				if group != "" {
					out.WriteString("\n")
				}
				decimal(group, total.label, total.kWh, "kWh")
				group = ""
			}
		}

		if s.ACEco != nil && s.DCEco != nil {
			eco := func(e ecoMode) string {
				return fmt.Sprintf("%-3s  %s", onOff(e.On), paint(dim, fmt.Sprintf("%d h below %d W", e.Hours, e.Watts)))
			}
			out.WriteString("\n")
			text("ECO", "AC", eco(*s.ACEco))
			text("", "DC", eco(*s.DCEco))
		}
		if s.PowerLifting != nil {
			out.WriteString("\n")
			text("Lifting", "Power", onOff(*s.PowerLifting))
		}

		list := func(group string, names []string) {
			if names == nil {
				return // not read
			}
			out.WriteString("\n")
			style := red
			if len(names) == 0 {
				style, names = dim, []string{"none"}
			}
			for _, name := range names {
				out.WriteString("  " + paint(bold, fmt.Sprintf("%-*s", groupWidth, group)) + "  " + paint(style, name) + "\n")
				group = ""
			}
		}
		list("Alarms", s.Alarms)
		list("Faults", s.Faults)

		out.WriteString("\n")
		group := "Raw"
		for _, r := range rawRegisters {
			if v, ok := s.Raw[r]; ok {
				row(group, fmt.Sprintf("Register %d", r), fmt.Sprint(v), "", "")
				group = ""
			}
		}
	}
	out.WriteString("\n")
	return out.String()
}

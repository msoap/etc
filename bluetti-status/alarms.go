package main

import "fmt"

// Names of alarm and fault bits of portable stations: one list per register, lowest bit first.
// Ported from voltkeeper (MIT license, Copyright (c) 2026 Michael McCallister),
// src/voltkeeper/core/devices/_v2_alarm_tables.py.
var alarmNames = [][]string{
	{
		"Grid voltage high",
		"Grid voltage low",
		"Grid frequency high",
		"Grid frequency low",
		"Grid oscillation",
		"Networking operation abnormal",
		"Grid connection fault",
		"Accessory malfunction",
		"PV configuration error",
		"Grid 2 voltage high",
		"Grid 2 voltage low",
		"Grid 2 frequency high",
		"Grid 2 frequency low",
		"Grid 2 oscillation",
		"Grid not connected",
	},
	{
		"Battery pack communication abnormal",
		"IoT communication error",
		"UPS input overvoltage",
		"UPS input undervoltage",
		"UPS input overcurrent",
		"UPS input overtemperature",
		"UPS precharge fault",
		"UPS hardware fault",
	},
}

var faultNames = [][]string{
	{
		"Inverter overload",
		"Inverter over temperature",
		"Inverter short circuit",
		"Inverter output fault",
		"LLC output error",
		"Bus over voltage",
		"Bus low voltage",
		"Hardware inverter overcurrent",
		"Hardware input overcurrent",
		"Battery voltage high",
		"Battery voltage low",
		"Main relay failure",
		"Grid relay failure",
		"Calibration fail",
		"Auxiliary battery malfunction",
		"Fan error",
	},
	{
		"Multihost error",
		"Phase loss",
		"Multi-machine communication abnormal",
		"Multi-machine synchronization abnormal",
		"Multi-machine configuration abnormal",
		"Generator voltage abnormal",
		"System initialization failure",
		"Parallel relay failure",
		"Grid input overcurrent",
		"System overload",
		"DC output overload",
		"Inverter low temperature",
	},
	{
		"PV1 over voltage",
		"PV2 over voltage",
		"PV3 over voltage",
		"PV1 overcurrent",
		"PV2 overcurrent",
		"PV3 overcurrent",
		"PV1 over temperature",
		"PV2 over temperature",
		"PV3 over temperature",
		"PV precharge fault",
		"PV1 hardware error",
		"PV2 hardware error",
		"PV3 hardware error",
		"PV insulation resistance fault",
	},
	{
		"PV4 over voltage",
		"PV4 overcurrent",
		"PV4 over temperature",
		"PV4 hardware error",
		"PV1 low temperature",
		"PV2 low temperature",
		"PV3 low temperature",
		"PV4 low temperature",
	},
	{
		"DC output short circuit",
		"DC output voltage high",
		"DC output current high",
		"DC output over temperature",
		"DC output failure",
		"BMS communication failure",
		"Inverter string communication failure",
		"RTC error",
		"EEPROM error",
		"BMS system fault",
		"Controller temperature too high",
		"Zero drift abnormal (DSP)",
		"DC output low temperature",
		"Leakage current fault",
		"Insulation resistance fault",
	},
}

// decodeBits names the bits set in the registers of block b. It returns nil when
// the block was not read, and an empty list when no bit is set.
func decodeBits(regs map[uint16]uint16, b block, names [][]string) []string {
	if _, ok := regs[b.start]; !ok {
		return nil
	}
	set := []string{}
	for i := range int(b.count) {
		addr := b.start + uint16(i)
		for bit := range 16 {
			if regs[addr]>>bit&1 == 0 {
				continue
			}
			name := fmt.Sprintf("Unknown (register %d, bit %d)", addr, bit)
			if i < len(names) && bit < len(names[i]) {
				name = names[i][bit]
			}
			set = append(set, name)
		}
	}
	return set
}

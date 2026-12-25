// Bluetti power station status over Bluetooth LE (macOS / Linux). Read-only.
//
// Works with stations that use the V2 register layout (AC180, EL100V2, etc.),
// not the older V1 layout (AC300, EB3A, etc.).
//
//	go build
//	./bluetti-status scan
//	./bluetti-status read <address>
//	./bluetti-status read <address> -watch 30 -json
//
// On macOS the address is a UUID assigned by the system, not a MAC address.
// Close the Bluetti phone app while reading.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"tinygo.org/x/bluetooth"
)

const scanTime = 8 * time.Second

const usage = `Bluetti power station status over Bluetooth

Usage:
  bluetti-status scan                      list nearby BLE devices
  bluetti-status read [address] [options]  read the current status

The default address is taken from the BLUETTI_DEV environment variable,
or from a BLUETTI_DEV=address line in ~/.config/bluetti-status.conf

Run "bluetti-status read -h" to see the options.
`

type readOptions struct {
	address      string
	modes        []bool // encryption settings to try
	hoursPerUnit float64
	watch        time.Duration
	json         bool
	verbose      bool
	color        bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second Ctrl-C exits immediately
	os.Exit(run(ctx, os.Args[1:]))
}

func run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	var err error
	switch cmd, rest := args[0], args[1:]; cmd {
	case "-h", "--help", "help":
		fmt.Print(usage)
		return 0
	case "scan":
		if len(rest) > 0 {
			return usageError(fmt.Errorf("unexpected argument %q", rest[0]))
		}
		err = scan(ctx)
	case "read":
		opts, parseErr := parseReadOptions(rest)
		if errors.Is(parseErr, flag.ErrHelp) {
			return 0
		}
		if parseErr != nil {
			return 2 // already reported, along with the options
		}
		err = read(ctx, opts)
	default:
		return usageError(fmt.Errorf("unknown command %q", cmd))
	}
	if ctx.Err() != nil {
		return 130
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	return 0
}

func usageError(err error) int {
	fmt.Fprintf(os.Stderr, "Error: %v\n\n%s", err, usage)
	return 2
}

// parseReadOptions reports any error to the user itself, as the flag package does.
func parseReadOptions(args []string) (readOptions, error) {
	opts := readOptions{modes: []bool{true, false}, hoursPerUnit: 0.1}

	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: bluetti-status read [address] [options]")
		fs.PrintDefaults()
	}
	fs.Func("encryption", "encryption `mode`: auto, on or off (default auto)", func(v string) error {
		switch v {
		case "auto":
			opts.modes = []bool{true, false}
		case "on":
			opts.modes = []bool{true}
		case "off":
			opts.modes = []bool{false}
		default:
			return errors.New("must be auto, on or off")
		}
		return nil
	})
	fs.Func("time-unit", "`unit` of registers 104/105: 0.1h or min (default 0.1h)", func(v string) error {
		switch v {
		case "0.1h":
			opts.hoursPerUnit = 0.1
		case "min":
			opts.hoursPerUnit = 1.0 / 60
		default:
			return errors.New("must be 0.1h or min")
		}
		return nil
	})
	watch := fs.Uint("watch", 0, "repeat every `N` seconds")
	fs.BoolVar(&opts.json, "json", false, "print JSON")
	fs.BoolVar(&opts.verbose, "verbose", false, "also read and show alarms, lifetime energy, AC details, ECO mode, power lifting,\nraw registers and whether encryption is used")

	// The flag package stops at the first positional argument, but options may follow the address.
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return readOptions{}, err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	var err error
	switch len(positional) {
	case 0:
		opts.address, err = defaultAddress()
	case 1:
		opts.address = positional[0]
	default:
		err = errors.New("read needs only one address")
	}
	if err != nil {
		fmt.Fprintln(fs.Output(), err)
		fs.Usage()
		return readOptions{}, err
	}
	opts.watch = time.Duration(*watch) * time.Second
	return opts, nil
}

func scan(ctx context.Context) error {
	if err := enableBluetooth(); err != nil {
		return err
	}
	seen := make(map[string]bool)
	return scanDevices(ctx, scanTime, func(r bluetooth.ScanResult) bool {
		addr := r.Address.String()
		if name := r.LocalName(); name != "" && !seen[addr] {
			seen[addr] = true
			fmt.Printf("%s  %s\n", addr, name)
		}
		return false
	})
}

func read(ctx context.Context, opts readOptions) error {
	if err := enableBluetooth(); err != nil {
		return err
	}
	opts.color = supportsColor(os.Stdout)
	clearFirst := opts.watch > 0 && !opts.json && supportsANSI(os.Stdout)
	modes := opts.modes
	for {
		regs, encrypted, err := fetchAny(ctx, opts.address, modes, opts.verbose)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			// Only now, so that the previous status stays on the screen while reading.
			if clearFirst {
				fmt.Print(clearScreen)
			}
			if len(modes) > 1 {
				if opts.verbose {
					fmt.Fprintln(os.Stderr, "Encryption:", map[bool]string{true: "yes", false: "no"}[encrypted])
				}
				modes = []bool{encrypted} // keep using the mode that worked
			}
			err = show(os.Stdout, decode(regs, opts.hoursPerUnit), opts)
		}
		if opts.watch == 0 {
			return err
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(opts.watch):
		}
	}
}

// fetchAny tries the encryption modes in order. It moves on only when the
// station did not start the handshake; other errors don't depend on the mode.
func fetchAny(ctx context.Context, address string, modes []bool, verbose bool) (regs map[uint16]uint16, encrypted bool, err error) {
	for _, encrypted = range modes {
		regs, err = fetch(ctx, address, encrypted, verbose)
		if !errors.Is(err, errNoChallenge) {
			break
		}
	}
	return regs, encrypted, err
}

func show(w io.Writer, s status, opts readOptions) error {
	if opts.json {
		return json.NewEncoder(w).Encode(s)
	}
	_, err := io.WriteString(w, render(s, opts.verbose, opts.color))
	return err
}

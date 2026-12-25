// E-bike battery status over Bluetooth LE (macOS / Linux). Read-only.
//
// Works with batteries that have a JBD (Jiabaida, XiaoXiang) management board,
// i.e. those supported by the XiaoXiangElectric phone app.
//
//	go build
//	./bike-battery-status scan
//	./bike-battery-status read <address>
//	./bike-battery-status read <address> -watch 30 -json
//
// On macOS the address is a UUID assigned by the system, not a MAC address.
// Close the phone app while reading.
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

const usage = `E-bike battery status over Bluetooth

Usage:
  bike-battery-status scan                      list nearby BLE devices
  bike-battery-status read [address] [options]  read the current status

The default address is taken from the BIKE_BATTERY_DEV environment variable,
or from a BIKE_BATTERY_DEV=address line in ~/.config/bike-battery-status.conf

Run "bike-battery-status read -h" to see the options.
`

type readOptions struct {
	address string
	watch   time.Duration
	json    bool
	verbose bool
	color   bool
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
	var opts readOptions
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: bike-battery-status read [address] [options]")
		fs.PrintDefaults()
	}
	watch := fs.Uint("watch", 0, "repeat every `N` seconds")
	fs.BoolVar(&opts.json, "json", false, "print JSON")
	fs.BoolVar(&opts.verbose, "verbose", false, "print the raw data exchanged with the battery to stderr")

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
	// With -verbose the raw data comes before the status and must not be erased.
	clearFirst := opts.watch > 0 && !opts.json && !opts.verbose && supportsANSI(os.Stdout)
	var trace func(string, []byte)
	if opts.verbose {
		trace = func(direction string, p []byte) { fmt.Fprintf(os.Stderr, "%s % x\n", direction, p) }
	}
	for {
		s, err := fetch(ctx, opts.address, trace)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			// Only now, so that the previous status stays on the screen while reading.
			if clearFirst {
				fmt.Print(clearScreen)
			}
			err = show(os.Stdout, s, opts)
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

func show(w io.Writer, s status, opts readOptions) error {
	if opts.json {
		return json.NewEncoder(w).Encode(s)
	}
	_, err := io.WriteString(w, render(s, opts.color))
	return err
}

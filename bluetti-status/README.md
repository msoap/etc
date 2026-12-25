bluetti-status
==============

Utility for show status of Bluetti power station over Bluetooth LE (macOS / Linux). Read-only, it doesn't change any settings of the station.

Works with stations that use the V2 register layout (AC180, EL100V2, etc.), not the older V1 layout (AC300, EB3A, etc.).

Install
-------

    go install github.com/msoap/etc/bluetti-status@latest

Usage
-----

    bluetti-status scan                      # list nearby BLE devices
    bluetti-status read <address> [options]  # read the current status

    -watch N
        Repeat every N seconds
    -json
        Print JSON
    -verbose
        Also show raw registers and whether encryption is used
    -encryption mode
        Encryption mode: auto, on or off (default auto)
    -time-unit unit
        Unit of the time registers (104/105): 0.1h or min (default 0.1h)

Example of output:

    $ bluetti-status read <address>
      Bluetti AC180

      Battery   85 %  █████████████████░░░  charging

      Input    Grid             350 W  230.1 V
               DC / solar         0 W    0.0 V

      Output   AC                45 W
               DC                12 W

      Time     To full          1.2 h

Notes
-----

  * On macOS the address is a UUID assigned by the system, not a MAC address, use `scan` to find it
  * Close the Bluetti phone app while reading
  * On macOS the terminal needs permission to use Bluetooth
  * Battery status is one of: idle, charging, discharging, floating. Time to full is shown only when charging, time to empty only when discharging (JSON always has both)
  * If the time to full/empty doesn't match the station's display, try `-time-unit min`: some models may use minutes
  * Input voltages are shown only if the station provides them, values below 0.5 V are shown as 0 (JSON has them as is)

The protocol details (encryption, registers) are ported from the bluetti-bt-lib Python library.

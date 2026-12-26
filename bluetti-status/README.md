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
    bluetti-status read [address] [options]  # read the current status

    -watch N
        Repeat every N seconds
    -timeout N
        Give up a reading after N seconds (default 60)
    -json
        Print JSON
    -verbose
        Also read and show alarms and faults, lifetime energy, grid frequency, AC output voltage
        and frequency, ECO mode, power lifting, raw registers and whether encryption is used
    -encryption mode
        Encryption mode: auto, on or off (default auto)
    -time-unit unit
        Unit of the time registers (104/105): 0.1h or min (default 0.1h)

The address can be omitted if it is saved in the `BLUETTI_DEV` environment variable or in the `~/.config/bluetti-status.conf` file (the variable takes precedence):

    BLUETTI_DEV=<address>

Example of output:

    $ bluetti-status read <address>
      Bluetti AC180

      Battery   85 %  █████████████████░░░  charging
               Voltage          27.1 V
               Current          10.4 A
               Temperature        25 °C
               Health            100 %
               Cycles             34
               Charge mode    standard

      Input    Grid              350 W  230.1 V   1.5 A
               DC / solar          0 W    0.0 V

      Output   AC                 45 W  on
               DC                 12 W  on

      Time     To full           1.2 h

Notes
-----

  * On macOS the address is a UUID assigned by the system, not a MAC address, use `scan` to find it
  * Close the Bluetti phone app while reading
  * On macOS the terminal needs permission to use Bluetooth
  * If Bluetooth stops responding, the utility exits with an error shortly after the timeout, also with `-watch`
  * With `-timeout` below about 40 seconds, set `-encryption off` for a station without encryption: detecting that takes 20 seconds and a second connection
  * Battery status is one of: idle, charging, discharging, floating. Time to full is shown only when charging, time to empty only when discharging (JSON always has both)
  * If the time to full/empty doesn't match the station's display, try `-time-unit min`: some models may use minutes
  * Values that the station doesn't provide are not shown
  * Input voltages below 0.5 V are shown as 0, input currents and grid frequency are shown only when there is input power (JSON has them as is)
  * JSON has the additional values only with `-verbose`
  * Lifetime energy totals that are 0 are not shown, because some stations don't count all of them (JSON has them as is)
  * The cycle count is not confirmed, it may be something else on some stations
  * The scale of the battery voltage differs between models, it is detected from the value. The battery current is assumed to be in 0.1 A

The protocol details (encryption, registers) are ported from the [bluetti-bt-lib](https://github.com/Patrick762/bluetti-bt-lib), [bluetti-bt-connect-lib](https://github.com/Ellmondo/bluetti-bt-connect-lib) and [voltkeeper](https://github.com/mikemccllstr/voltkeeper) projects.

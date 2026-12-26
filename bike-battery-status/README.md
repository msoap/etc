bike-battery-status
===================

Utility for show status of e-bike battery over Bluetooth LE (macOS / Linux). Read-only, it doesn't change any settings of the battery.

Works with batteries that have a JBD (Jiabaida, XiaoXiang) management board, the ones used with the XiaoXiangElectric phone app.

Install
-------

    go install github.com/msoap/etc/bike-battery-status@latest

Usage
-----

    bike-battery-status scan                      # list nearby BLE devices
    bike-battery-status read [address] [options]  # read the current status

    -watch N
        Repeat every N seconds
    -timeout N
        Give up a reading after N seconds (default 30)
    -json
        Print JSON
    -verbose
        Print the raw data exchanged with the battery to stderr

The address can be omitted if it is saved in the `BIKE_BATTERY_DEV` environment variable or in the `~/.config/bike-battery-status.conf` file (the variable takes precedence):

    BIKE_BATTERY_DEV=<address>

Example of output:

    $ bike-battery-status read <address>
      E-bike battery JBD-EXAMPLE

      Battery   60 %  ████████████░░░░░░░░  idle
               Voltage         48.10 V
               Current          0.00 A
               Power             0.0 W
               Capacity         6.00 Ah  of 10.00 Ah
               Cycles             42
               Produced       2020-01-01

      MOS      Charge             on
               Discharge          on

      Temp     T1               20.0 °C
               T2               21.0 °C

      Cells    Highest         3.705 V
               Lowest          3.695 V
               Difference      0.010 V

               Cell 1          3.700 V
               Cell 2          3.701 V
               ...
               Cell 13         3.695 V  lowest

      Alarms   none

Notes
-----

  * On macOS the address is a UUID assigned by the system, not a MAC address, use `scan` to find it
  * Close the phone app while reading
  * On macOS the terminal needs permission to use Bluetooth
  * If Bluetooth stops responding, the utility exits with an error shortly after the timeout, also with `-watch`
  * Current and power are positive when charging, negative when discharging
  * A "cell" is a group of cells connected in parallel, the board can't measure them separately. For example, a pack of 65 cells with 13 voltages is 13S5P: 13 groups of 5 cells
  * MOS are the switches of the board that allow charging and discharging

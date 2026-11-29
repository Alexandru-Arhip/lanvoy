#!/bin/sh
# lab-ipmi starts ipmi_sim with what lab.sh put in /bmc: the configuration,
# the controller's commands, and the sensor records, compiled into the main
# sensor repository ipmi_sim keeps in its state, under its own name.
set -eu
mkdir -p /bmc/state/ipmi_sim/lab-metal
# -8 writes the sensor names as 8-bit text, which every client reads.
sdrcomp -8 -o /bmc/state/ipmi_sim/lab-metal/sdr.20.main /bmc/sensors.sdrs
exec ipmi_sim -n -c /bmc/lan.conf -f /bmc/lab.emu -s /bmc/state

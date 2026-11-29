#!/bin/sh
set -eu

# Releases before the JIT config moved out of argv pass it as --jitconfig.
if [ "$#" -eq 0 ]; then
    test "${ACTIONS_RUNNER_INPUT_JITCONFIG:-}" = upgrade-fixture-jit
else
    test "$#" -eq 2
    test "$1" = --jitconfig
    test "$2" = upgrade-fixture-jit
fi
test "$(id -u)" = 1001
echo runquill-upgrade-job-executed

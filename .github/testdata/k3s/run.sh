#!/bin/sh
set -eu

test "$#" -eq 0
test "$ACTIONS_RUNNER_INPUT_JITCONFIG" = integration-fixture
test "$(id -u)" = 1001
test ! -e /runquill/config
test ! -e /runquill-secret/config
test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token

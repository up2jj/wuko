#!/bin/sh
# Runs only in the disposable Alpine guest.
set -eu
export PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
finish() {
    if [ "$?" != 0 ]; then
        echo "OpenRC integration failed"
        cat /var/log/wuko/*.log /home/tester/.config/rc/logs/*.log || :
        ps
    fi
    poweroff -f
}
mount -t proc proc /proc
grep -qw wuko_openrc_guest /proc/cmdline
trap finish EXIT
mount -t sysfs sys /sys
mount -t devtmpfs dev /dev
mkdir -p /run/user/1000
adduser -D tester
chown tester /run/user/1000
chmod 700 /run/user/1000
echo 'rc_start_wait=1000' >> /etc/rc.conf
openrc default
cd /home/tester
cat > workflow.yaml <<'YAML'
version: 1
name: openrc
steps:
  - id: mark
    type: shell
    with:
      script: |
        id -u >> runs
        if [ -e retry ]; then
          rm retry
          exit 1
        fi
        if [ -e hold ]; then
          echo $$ > child
          exec sleep 120
        fi
        if [ -e slow ]; then
          rm slow
          trap 'sleep 1; touch cleaned; exit 1' TERM
          echo $$ > child
          while :; do sleep 0.1; done
        fi
        if [ -e recovering ] && [ ! -e cleaned ]; then
          touch overlapped
        fi
YAML

user() {
    su tester -c "cd /home/tester && export XDG_RUNTIME_DIR=/run/user/1000 && $*"
}
service_cmd() {
    if [ "$scope" = system ]; then
        wuko service "$1" check --scope system
    else
        user wuko service "$1" check
    fi
}
wait_for() {
    for attempt in $(seq 1 100); do
        if "$@"; then return 0; fi
        sleep 0.1
    done
    echo "Timed out waiting for $*"
    return 1
}
gone() {
    ! kill -0 "$1" 2>/dev/null
}
completed() {
    service_cmd status | grep -q 'state: completed'
}
count() {
    [ "$(grep -c '^1000$' runs)" = "$1" ]
}
for scope in user system; do
    echo "Testing $scope"
    rm -f runs child
    if [ "$scope" = user ]; then
        su tester -c 'cd /home/tester && unset XDG_RUNTIME_DIR && wuko service install check --file workflow.yaml' | grep 'activation unconfirmed'
        [ ! -e runs ]
        user openrc --user default
    else
        wuko service install check --scope system --run-as tester --file workflow.yaml
    fi
    wait_for completed
    count 1
    if [ "$scope" = system ]; then
        su nobody -s /bin/sh -c 'wuko service status check --scope system' | grep 'state: completed'
        # Exercise shutdown and re-entry into the boot runlevel without
        # turning off autostart through the Wuko CLI.
        openrc nonetwork
        service_cmd status | grep 'state: stopped'
        rm runs
        openrc default
        wait_for completed
        count 1
    fi
    service_cmd status | grep 'autostart: enabled'
    service_cmd stop
    service_cmd status | grep 'autostart: disabled'
    touch retry
    service_cmd start
    wait_for count 2
    wait_for completed
    count 3
    touch retry
    service_cmd start
    wait_for count 4
    wait_for test ! -e retry
    service_cmd stop
    sleep 6
    count 4
    touch hold
    service_cmd start
    wait_for test -s child
    service_cmd stop
    if kill -0 "$(cat child)" 2>/dev/null; then exit 1; fi
    rm child
    service_cmd start
    wait_for test -s child
    if [ "$scope" = system ]; then
        pidfile=/run/wuko-check.pid
    else
        pidfile=/run/user/1000/wuko-check.pid
    fi
    kill -KILL "$(cat "$pidfile")"
    wait_for gone "$(cat child)"
    service_cmd status | grep 'state: crashed'
    rm hold child
    touch slow recovering
    service_cmd start
    wait_for test -s child
    kill -KILL "$(cat "$pidfile")"
    service_cmd start
    wait_for completed
    [ -e cleaned ]
    [ ! -e overlapped ]
    rm cleaned recovering
    # A reused PID must be neither reported as running nor signalled.
    sleep 300 &
    unrelated=$!
    echo "$unrelated" > "$pidfile"
    service_cmd status | grep 'state: crashed'
    service_cmd stop
    kill -0 "$unrelated"
    kill "$unrelated"
    rm -rf /var/log/wuko /home/tester/.config/rc/logs
    service_cmd start
    wait_for completed
    service_cmd uninstall
    service_cmd status | grep 'not installed'
    test -f workflow.yaml
done
# Keep a single workflow process across multiple scheduled attempts and
# while observing events. An explicit start must preserve the instance.
cat > observe.yaml <<'YAML'
version: 1
name: listener
steps:
  - id: events
    observe:
      source:
        type: signal
        with:
          signals: [SIGUSR1]
      steps:
        - id: event
          type: shell
          with:
            script: touch observed
  - id: ready
    type: shell
    with:
      script: echo '{{ .steps.events.source.pid }}' > listener
YAML
sed '/^name:/a cron: "*/2 * * * * *"' workflow.yaml > cron.yaml
for scope in user system; do
    rm -f listener observed runs
    if [ "$scope" = user ]; then
        user wuko service install check --backend openrc --file observe.yaml
        user wuko service install timer --file cron.yaml
    else
        wuko service install check --scope system --run-as tester --file observe.yaml
        wuko service install timer --scope system --run-as tester --file cron.yaml
    fi
    wait_for test -s listener
    pid=$(cat listener)
    service_cmd start
    kill -USR1 "$pid"
    wait_for test -e observed
    wait_for test -s runs
    sleep 3
    [ "$(wc -l < runs)" -gt 1 ]
    [ "$(cat listener)" = "$pid" ]
    service_cmd uninstall
    if [ "$scope" = user ]; then
        user wuko service uninstall timer
    else
        wuko service uninstall timer --scope system
    fi
done
echo WUKO_OPENRC_OK

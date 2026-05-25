# watchdog deploy — pickup for the NPM-host Ansible repo

The NPM (Nginx Proxy Manager) instance is containerised and managed by a
**separate Ansible codebase**. This file describes the one-time install that
the cycling-coach dev-helpers expect on the NPM **host** (not inside the
container). Pick the steps below up in that repo as a one-shot role/play.

The watchdog runs **on the host**, alongside the NPM container — it calls
NPM's admin API over HTTP/HTTPS like any other API consumer. It does not
need to live inside the container, and intentionally does not, so a container
recreate doesn't lose the watchdog binary or its `at` queue.

## What gets installed

| Path | Owner / mode | Purpose |
|--|--|--|
| `/usr/local/bin/coach-dev-flip-prod` | `root:root 0755` | The watchdog binary. Source: `scripts/dev/watchdog.sh` from this repo. |
| `/etc/coach-dev/npm.env` | `root:root 0600` | Credentials + proxy IDs + rollback path. Secrets — restricted read. |
| `/var/lib/coach-dev/` | `<watchdog-user>:<group> 0700` | Working dir. The rollback JSON written by the laptop's `start-dev-stack.sh` over SSH lives here. |

The rollback file is *written by the laptop* during NPM flip (via SCP or
direct over the SSH session), and *read by the watchdog* when its at-job
fires. Both ends agree on its path via `ROLLBACK_FILE` in the env file.

## `/etc/coach-dev/npm.env` shape

```sh
# NPM admin API endpoint reachable from the host (typically loopback).
NPM_BASE_URL=http://127.0.0.1:81

# NPM admin user with API access enabled.
NPM_IDENTITY=admin@example.com
NPM_SECRET=...

# Numeric proxy host IDs for coach.tonio.cc and mcp-coach.tonio.cc — from
# the NPM admin UI URL, e.g. /nginx/proxy/<ID>/edit.
NPM_COACH_PROXY_ID=12
NPM_MCP_PROXY_ID=13

# Rollback JSON written by the laptop on session start, read here on
# auto-revert. Must be writable by the SSH user the laptop logs in as
# AND readable by the user the at-job runs as.
ROLLBACK_FILE=/var/lib/coach-dev/rollback.json
```

## SSH user requirements

The laptop's `start-dev-stack.sh` SSHes into the NPM host to:

1. SCP/upload the freshly-saved `rollback.json` to `ROLLBACK_FILE`.
2. Schedule the at-job: `echo /usr/local/bin/coach-dev-flip-prod | at now + 2 hours`.
3. On clean exit, run `atrm <job-id>` to cancel.

That SSH user therefore needs:

- passwordless key-based login from the laptop (operator's responsibility)
- `at` and `atq`/`atrm` in `$PATH`
- membership in the `at` allow list (typically: not in `/etc/at.deny`)
- write access to `ROLLBACK_FILE`'s directory
- the user the at-job runs *as* must be the SSH user (the at-job inherits
  the calling user's identity by default), so that user also needs read
  access to `/etc/coach-dev/npm.env` — either by ownership, group, or sudoers

A clean way is a dedicated `coach-dev` system user whose `~/.ssh/authorized_keys`
holds the operator's laptop key, who owns `/var/lib/coach-dev/`, and who has
group-read on `/etc/coach-dev/npm.env`:

```yaml
# Sketch — adapt to the existing Ansible structure.
- name: coach-dev user
  user:
    name: coach-dev
    system: yes
    home: /var/lib/coach-dev
    shell: /bin/bash
    create_home: yes
  # home dir mode is the working dir for rollback.json

- name: coach-dev npm.env
  copy:
    src: npm.env
    dest: /etc/coach-dev/npm.env
    owner: root
    group: coach-dev
    mode: '0640'
  no_log: true

- name: coach-dev watchdog binary
  copy:
    src: watchdog.sh         # from cycling-coach/scripts/dev/watchdog.sh
    dest: /usr/local/bin/coach-dev-flip-prod
    owner: root
    group: root
    mode: '0755'

- name: ensure at is installed and running
  apt:
    name: at
    state: present
- service:
    name: atd
    enabled: yes
    state: started

- name: ensure curl + jq present
  apt:
    name: [curl, jq]
    state: present

- name: authorize laptop SSH key
  authorized_key:
    user: coach-dev
    key: "{{ operator_laptop_ssh_pubkey }}"
```

## Validation (run on the NPM host after install)

```sh
# Confirm the env loads and required tools are present.
sudo -u coach-dev bash -c 'set -a; source /etc/coach-dev/npm.env; set +a; \
  command -v curl jq logger at atrm'

# Dry-run the watchdog — does NOT call NPM, prints what it would do.
# Requires a rollback.json to exist; create a synthetic one first:
echo "{\"$NPM_COACH_PROXY_ID\":\"prod-coach\",\"$NPM_MCP_PROXY_ID\":\"prod-mcp\"}" \
  | sudo -u coach-dev tee /var/lib/coach-dev/rollback.json

sudo -u coach-dev /usr/local/bin/coach-dev-flip-prod --dry-run
# Expected stderr:
#   [coach-dev-watchdog] DRY-RUN: would PUT proxy 12 → prod-coach
#   [coach-dev-watchdog] DRY-RUN: would PUT proxy 13 → prod-mcp
#   [coach-dev-watchdog] watchdog complete

# Clean up the synthetic rollback file.
sudo rm /var/lib/coach-dev/rollback.json
```

## Real-world test (after the laptop side ships)

From the laptop:

```sh
./scripts/dev/start-dev-stack.sh --max-runtime "2 minutes"
# Ctrl-A d to detach immediately → start-dev-stack.sh reverts NPM cleanly,
# at-job is atrm'd.
```

Then test the watchdog firing path:

```sh
./scripts/dev/start-dev-stack.sh --max-runtime "2 minutes" &
UPPID=$!
sleep 5
kill -9 $UPPID        # simulate laptop crash — no trap fires
# Wait > 2 minutes. Then on NPM host:
sudo journalctl -t coach-dev-watchdog --since "-5min"
# Expect: "reverted proxy <id> → <prod-host>" for both proxies.
```

## What changes when NPM proxy IDs change

Both `NPM_COACH_PROXY_ID` and `NPM_MCP_PROXY_ID` in `/etc/coach-dev/npm.env`
need updating. There is no other coupling — the watchdog has no other
knowledge of NPM internals.

## Security notes

- `/etc/coach-dev/npm.env` holds NPM admin credentials. `0640` with group
  `coach-dev` is the minimum useful permission; do not widen.
- The NPM admin user used here can edit any proxy host. If you want defence
  in depth, create a dedicated NPM user with role limited to the two proxy
  IDs (NPM supports per-user proxy ownership) and use that user's creds.
- The watchdog has no network listener; it's invoked only by `at`. There's
  no inbound surface to harden.

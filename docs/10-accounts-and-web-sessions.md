# 10 · Accounts and browser-created sessions

> Audience: operators who use more than one Google account with `golab`, or who
> start runtimes in the Colab Web UI and want to drive them from the CLI.
> Status: design locked by the requester; command surface tracks the
> implementation on `main` and is verified against `golab help` before release.

## 1. Why this exists

`golab` historically held **one** OAuth identity (a keyring entry plus a
`sessions.json` file) and could only attach a browser-created runtime by being
given its exact Public API resource name. The Public API also needs GCP-side
prerequisites (enable `colaboratory.googleapis.com`, set a billing/quota
project) that no CLI flag can create.

This release adds two things:

1. **Named accounts with isolated sessions.** Each Google identity gets its own
   token and its own session store. An existing single-identity installation is
   migrated to the account `default` with no data loss.
2. **Browser-created sessions as first-class sessions.** The CLI discovers
   runtimes created in the Web UI on **either** control plane, lists them, and
   imports them into the active account's local session store.

## 2. Account model

| Concept | Storage | Compatibility |
|---|---|---|
| Account registry | `<config>/accounts.json`, versioned, mode 0600, atomic write | Missing file ⇒ create `default` |
| Default account token | Keyring `google-colab-cli` / `oauth_token`, fallback `<config>/oauth_token.json` | **Unchanged** legacy location |
| Named account token | Keyring `google-colab-cli` / `oauth_token:<name>`, fallback `<config>/oauth_token_<name>.json` mode 0600 | New |
| Default account sessions | `<config>/sessions.json` | **Unchanged** legacy path |
| Named account sessions | Derived, safely-named per-account file in the same config dir | New |

Account names are validated by an allowlist: no path separators, `..`, absolute
paths or reserved device names. Tokens are never printed, logged or placed in a
command line; all errors are redacted.

## 3. Commands

```bash
golab account add NAME          # OAuth flow for NAME; the browser consent is human-only
golab account list              # names, email (when known), active marker; --json supported
golab account show NAME         # non-secret metadata only
golab account use NAME          # set the active account for subsequent invocations
golab account remove NAME       # refuse the active account unless explicitly overridden;
                                # refuse the last remaining account; warns about local
                                # sessions BEFORE clearing the token, and refuses (unless
                                # --force) when the session store cannot be read

GOLAB_ACCOUNT=work golab sessions        # one-shot override
golab --account work sessions            # equivalent global flag
```

Every session command (`new`, `sessions`, `status`, `stop`, `use`, `exec`, …)
resolves its store from the active account. With no account configuration at
all, the active account is `default` and behaviour is exactly as before.

**Human-only:** the OAuth consent in `account add`, GCP quota-project setup for
the Public API, and any Drive browser approval are not automated. `account add`
must report that plainly rather than blocking on a TTY that may not exist.

### Provider and scopes for an account profile

The per-account `Provider`/`Scopes` recorded in `accounts.json` at `add`
time are authoritative for later invocations of that profile, with one
override: a flag **explicitly changed on the command line** wins over the
stored profile. Resolution order is: explicit factory override
(clear-by-profile, below) → explicitly changed `--auth`/`--scopes`
flag → stored profile value → invocation-global environment/default
(`COLAB_AUTH`/`COLAB_SCOPES`, then `oauth2`/`full`). An env-seeded value
alone does **not** override a stored profile. In particular, an `adc`
profile keeps constructing the ADC provider on later invocations even
when the global default is `oauth2`, and its recorded scope set (mapped
back to full/minimal) drives sign-in instead of forcing re-consent on
every run; pass `--auth`/`--scopes` explicitly to override for one
invocation. The same resolution is used by `app.New` (active profile),
the per-account factory (sign-in/lookup), `whoami`'s displayed provider
and the control-plane client's scope set.

- **At `account add`:** the new profile records the effective provider
  for that invocation, resolved from the global `--auth` flag /
  `COLAB_AUTH` (a not-yet-existing profile has no stored value to win).
  The `add` subcommand's own `--provider` flag defaults to `oauth2`;
  when explicitly set and different from the effective provider, `add`
  is refused with a usage error naming both values instead of recording
  one provider while signing in under another. Sign-in runs under the
  effective provider, so the human-only banner only claims interactive
  OAuth consent for `oauth2`.
- **At `account remove`:** the token is cleared by the *removed profile's
  stored* provider (read before the profile is deleted). Removing an
  `oauth2` profile under `--auth=adc` still deletes its
  `oauth_token:<name>` keyring entry and fallback file; an `adc` profile
  clears no per-account token entry at all (below).

`Scopes` are recorded at `add` time from that invocation's
`--scopes`/`COLAB_SCOPES` (an explicitly changed `--scopes` flag at add
time is stored, so later non-explicit invocations reproduce it). If an
explicitly changed scope mode differs from the stored token's requested
scopes, the token policy forces fresh consent as before.

Account names are unique **case-insensitively**: adding `Alice` when
`alice` exists (in any casing) is refused, because derived per-account
files differ only by case and would collide on case-insensitive volumes.
Lookups remain exact-case against the stored name.

An explicit sessions-file override (`--config` / `COLAB_SESSIONS_FILE`)
names one shared file, so combining it with a **named** account is
refused outright — it would silently share that file across accounts
while settings/history/tokens stay isolated. The `default` account may
still use an explicit override; `account show` and
`status --all-accounts` report the store the invocation actually opened
for the active account.

Two `adc` profiles share the machine's single gcloud identity: ADC
consent is not per-account, there is no `oauth_token:<name>` entry for an
ADC profile, and there is no per-account ADC isolation — VMs allocated
under any ADC profile bill to that shared gcloud identity. The legacy
`token.json` one-time migration is owned by the `default` account only; a
named account's first sign-in never imports or deletes it.

## 4. Browser-created sessions

```bash
golab sessions --web             # list runtimes created in the Web UI (read-only List)
golab attach --all               # import every discovered Web UI runtime not already local
golab attach --runtime runtimes/r-abc --session mynotebook
golab attach --runtime runtimes/r-abc --refresh   # renew a stale proxy token/URL
```

Key properties:

- `sessions --web` and `attach` use the same `List` call on **both** planes. On
  the legacy tunnel plane no GCP setup is required. The Public API path still
  requires the documented GCP prerequisites, which remain human-only.
- `attach` never calls `POST /assign` and never allocates a runtime. It only
  writes a local session record from data already returned by the read-only
  List, so a Web UI runtime keeps running in the browser.
- Runtime proxy tokens expire. `--refresh` re-reads the runtime from the live
  List and updates the local token/URL/expiry without changing the session name
  or any other local state.
- `--all` is idempotent: already-attached runtimes are reported as skipped, not
  duplicated or overwritten. Session names are derived from the runtime id and
  validated against the same rules as `new` (including Windows reserved names).
- If a control plane cannot expose Web UI runtimes, the command says so
  explicitly; it never presents an empty list as success.

## 5. Safety rules

1. Treat a Web UI runtime as someone else's billable resource until attached:
   confirm the runtime id and the active account before `stop`.
2. Never paste a proxy token, cookie or OAuth code into a tool argument or a
   config file. `attach` obtains the token from the authenticated List.
3. Account removal destroys local credentials for that account; it does **not**
   stop or delete any remote runtime. Run `GOLAB_ACCOUNT=<name> golab stop --all`
   first if that is intended. Removal first lists the account's local sessions
   and warns (before clearing anything) that their remote VMs may be orphaned;
   if the session store cannot be read (e.g. it is corrupt) removal is refused
   unless `--force` is given. Removing the `default` account deletes its local
   state (sessions, settings, fallback token file and flat history files) just
   like a named account, so a later re-added `default` starts empty; named
   accounts' history subdirectories are never touched by another account's
   removal.
4. Session names are local to an account. The same name can exist in two
   accounts without collision, and the active account always decides which one
   a command addresses.

## 6. Verification status

Unit and fake-driven tests cover migration from a legacy single-identity
install, account add/list/use/remove/show, per-account session isolation, the
`GOLAB_ACCOUNT` and `--account` overrides, attach on both planes, `--all`
idempotency and `--refresh`. A real OAuth consent, a real browser-created
runtime and GCP quota setup remain human-only and are not claimed as verified.

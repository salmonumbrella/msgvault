---
last_edited: "2027-01-01"
title: External Person Enrichment
description: Look up public profile information with explicit provider policies, request limits, and opt-outs.
---

Use external enrichment to look up public information about tracked people and
add supported results to their profile fact history. Enrichment sends selected
identifiers, such as a name and current company, to Exa or Sixtyfour. It does
not send archived conversations;
[profile sweeps](/docs/usage/people-automation/) handle facts extracted from
your archive.

Enrichment is disabled by default, and each provider needs its own policy,
request limits, and consent. Existing
[fact pins](/docs/usage/people-automation/#understand-and-correct-automatic-facts)
also apply to enrichment results.

## Choose a provider and eligible identifiers

| Provider mode | Identity required in the saved profile | Result path |
|---|---|---|
| Exa `people` | A public profile URL, or both name and current company | One typed person result; supported fields include location and employment |
| Exa `deep` or `deep-reasoning` | A public profile URL | Structured results for the requested supported fields |
| Sixtyfour | Both name and current company | An asynchronous job, polled until completion or its age limit |

`allowed_identifiers` lists the exact identifier classes the provider may
receive: `name`, `email`, `phone`, `current_company`, and
`public_profile_url`. Having a field locally does not override that list. For
Sixtyfour, the allowed list must include both `name` and `current_company`.

Returned results still need to match the person and pass the fact resolver's
evidence checks. A provider response is a proposed claim, not an instruction to
overwrite the profile. An unsupported field or insufficient identity can stop
the request before it produces a useful result.

## Configure a bounded lookup

Before configuring a provider, create a
[saved profile](/docs/usage/people/#promote-a-durable-person) with the required
identity details and run `msgvault person track 7`. Then run
`msgvault person facts catalog` to see which fields automation can maintain;
configuration uses the catalog's **key**, not its slug.

Review the provider's retention and training terms, then configure the provider
either in the Web UI under **Settings → People** (**People lookups** and
**Providers**, where Exa and Sixtyfour policies and write-only API keys can be
created and edited) or in `config.toml` on the daemon host. The example below requests
only the shipped `location` field from Exa. Replace the posture strings with
your explicit assessment; msgvault records these assertions, and it does not
establish the provider's terms.

```toml
[people.enrichment]
enabled = true
schedule = "*/15 * * * *"
batch_size = 5
suppression_key_env = "MSGVAULT_ENRICHMENT_SUPPRESSION_KEY"

[[people.enrichment.providers]]
name = "public-profile"
kind = "exa"
enabled = true
api_key_env = "EXA_API_KEY"
mode = "people"
allowed_identifiers = ["name", "current_company"]
# Stable key for the seeded location field; verify with person facts catalog.
target_keys = ["2068efb0-9808-498b-ac3a-8e0a87d4513a"]
retention_posture = "provider-declared"
training_posture = "provider-declared"
refresh_interval = "720h"
max_requests_per_run = 5
max_requests_per_day = 20
```

Set `EXA_API_KEY` and `MSGVAULT_ENRICHMENT_SUPPRESSION_KEY` in the daemon's
environment, then restart the daemon. The suppression key must be a persistent
secret of at least 32 bytes. It creates keyed fingerprints for opt-outs; keep
it with your deployment secrets and backups. Replacing it without migrating the
saved suppression state causes a key-mismatch error.

By default, Exa uses `https://api.exa.ai/search`. Sixtyfour uses
`https://api.sixtyfour.ai/people-intelligence-async` and
`https://api.sixtyfour.ai/job-status`, requires an explicit `tier`, and uses
`SIXTYFOUR_API_KEY` by default. Its request and polling endpoints must share
the same origin. Neither provider accepts HTTP endpoints.

For Sixtyfour, the polling interval defaults to 30 seconds, the maximum job age
to 15 minutes, and the retry count to 5. Provider requests default to a
one-minute timeout. You must set `refresh_interval`, `target_keys`,
`max_requests_per_run`, and `max_requests_per_day` explicitly. Sensitive
targets also require `allow_sensitive_targets = true`.

Current provider adapters enforce request limits and reject positive hard
monetary caps because they cannot guarantee the provider's maximum charge.
Leaving the three `max_cost_usd_micros_*` settings at zero selects
request-limit accounting; it does not make requests free.

## Review the policy and grant consent

Restarting the daemon with a valid configuration registers the exact provider
policy, without granting consent:

```bash
msgvault daemon restart
msgvault person enrichment profiles --json
msgvault person enrichment status --json
```

Review the full policy and copy the intended profile's fingerprint. Owner MCP
sessions can also read existing enrichment policy with `get_enrichment_policy`
and, when `--allow-enrichment-settings-writes` is enabled, request approved
changes to enabled state and numeric limits with `update_enrichment_policy`
(see [MCP write controls](chat.md#write-controls)). Then grant
consent and run a lookup for one person with a unique operation key:

```bash
msgvault person enrichment consent <fingerprint>
msgvault person enrichment run --person 7 --provider public-profile \
  --idempotency-key person-7-initial-lookup --json
```

If you retry that operation, reuse the same idempotency key. The command
prints the outcome for that person and the cost the provider reported. A job
waiting on a provider or retry delay can stay in progress, and the daemon
resumes queued and running work on later scheduled wakes. Tracking, changed
identity, expired claims, and the configured refresh interval can also create
maintenance work.

Any change to the consented policy creates a different fingerprint and requires
new consent. The exception is editing a field's description when you use Exa
`people` lookups. Exa never receives descriptions in that mode, so your consent
stays.
Sweep-provider consent and semantic-embedding consent do not cover external
enrichment.

## Look someone up from their page

Grant a provider consent first. Then open a saved person in **People** and find
**Research** on their **Details** tab:

1. Select **Look up**, and choose a provider if you have several. If msgvault
   doesn't keep this person updated yet, it asks to turn that on. That also
   allows scheduled lookups and, if set up, profile sweeps of your messages.
   Both can cost money.
2. Wait for the result. The page checks for it for five minutes; after that,
   reload the page to check again. If the lookup can't run yet, the page says
   why. Some lookups [wait for a scheduled run](#start-a-lookup-over-the-api).
3. Read what the lookup found, whether each detail was saved, and the pages
   behind it. Older lookups are folded below. The page lists the newest 200
   lookups; to read further back, [use the API](../api-server.md#person-research-history)
   with `before_id`.

If web lookups are off or no provider is ready, **Research** says what to do.
You can still read past lookups.

## Start a lookup over the API

Track the person and grant consent first. Copy the provider's fingerprint from
`msgvault person enrichment status`, then send it with a new key:

```bash
curl -X POST http://localhost:8080/api/v1/people/7/research/runs \
  -H "X-API-Key: $MSGVAULT_API_KEY" -H "Content-Type: application/json" \
  -d '{"profile_fingerprint": "<fingerprint>", "idempotency_key": "person-7-lookup-1"}'
```

The daemon starts the lookup in the background without waiting for the
schedule. Read the result from `GET /api/v1/people/7/research`.

Some results have to wait for a scheduled run:

- **The provider asks msgvault to check back.** Sixtyfour works this way.
- **msgvault has to retry**, such as after a rate limit.
- **The daily request limit is used up.** The lookup waits until after 00:00 UTC
  and then appears under a different `run_id`.
- **The daemon restarts before the lookup starts.** A later scheduled run does
  the lookup, and the result appears under a different `run_id`.
- **The daemon has no API key for the provider**, as `msgvault person enrichment
  status` shows. Save the key in Settings, or set it in the daemon's environment
  and restart, and a later scheduled run does the lookup.

## Take back a lookup that found someone else

A web lookup alone doesn't save values to a profile today. Its findings stay in
the research history unless other evidence, such as your mail, supports the same
value strongly enough.

Take a lookup back before you merge that person into another. A merge deletes
that person's lookups you haven't taken back. Any values saved from them move to
the surviving person, and you have to remove them by hand.

On the person's page, open **⋯** beside the lookup in **Research** and choose
**Not this person…**. After you confirm, the page lists what was removed and
what stayed because you edited it. Often nothing was removed.

To use the API instead, take the lookup's `attempt.id` from
`GET /api/v1/people/7/research`, then send:

```bash
curl -X POST http://localhost:8080/api/v1/people/7/research/attempts/12/take-back \
  -H "X-API-Key: $MSGVAULT_API_KEY"
```

The lookup's findings stop counting as support. Values and jobs saved only
because the lookup agreed are removed, even if your mail also suggested them. An
earlier value from another source can return in their place.

These stay:

- Links you saved from its sources.
- Values and jobs you edited. Making a job primary doesn't count as an edit.
- Values that other evidence was or is enough to save without this lookup. Other
  lookups count as evidence, so if two found the wrong person, take back both.
- Company records, even if the job there is removed.
- The lookup itself. `history` shows
  `Taken back: you said this is another person`.

A pin alone doesn't keep a value: take-back can remove a value from a pinned
field, and you can set it again afterwards.

Later lookups for this person still run, and the provider can still charge for
them. If one finds the same person from the same provider, msgvault saves
nothing. `history` then shows `Nothing saved: you said this is another person`.

How msgvault recognizes the same person depends on the provider:

- **Exa `people`** names the person it found. msgvault saves nothing when a
  later lookup returns that same person. Findings about a different person still
  count as support.
- **Exa `deep`, Exa `deep-reasoning`, and Sixtyfour** name no person. msgvault
  saves nothing when a later lookup has the same provider settings, sends the
  same details, and asks for the same fields. This applies even if the provider
  now finds the right person. Correct or add a detail the provider receives
  before you try again.

You can take back Exa `people` lookups made before msgvault had this feature, but
that blocks nothing later, because msgvault didn't record whom they found. If a
new lookup finds the same wrong person, take that one back too.

The [API reference](../api-server.md#take-back-a-person-lookup) explains the
answer and each refusal.

## Save a cited page as a link

In **Research** on the person's page, select **Save as link** beside a source.
Lookups you took back don't offer it. To use the API instead, take a citation's
`id` from the person's research history:

```bash
curl -X POST http://localhost:8080/api/v1/people/7/research/citations/3/link \
  -H "X-API-Key: $MSGVAULT_API_KEY"
```

Saving a link, like any contact edit, can queue a new lookup if the person is
tracked and a provider has consent. The provider may charge for it. The edit
also cancels any lookup still waiting for that person, so let it finish first.

The [API reference](../api-server.md#start-a-person-lookup) lists every refusal
and what to do about it.

## See what happened and fix problems

`history` lists past lookups, newest first, with the outcome and cost of each.
`status` shows each provider's setup problems, consent, requests today, reported
cost, and people waiting. Requests today and the daily limit count lookups, so
retries after a rate limit aren't counted again.

```bash
msgvault person enrichment history --person 7 --limit 20
msgvault person enrichment status
```

To see which pages back an Exa finding, open **Research** on the person's page,
or request `GET /api/v1/people/7/research` as the owner. In the response, match
each finding's `citation_ids` to the citations in that lookup. Sixtyfour
lookups have no cited pages. If you edit a field, the lookup keeps its original finding
and shows `still_current` as false.
You can read past lookups even when enrichment is disabled.

Costs are in millionths of a US dollar, and `unknown` means the provider
reported none. The `status` total leaves out charges the provider didn't
report. Exa reports an estimated cost, so its per-lookup amounts and totals are
estimates. `history` and `run` mark them `(estimate)`, and their `--json` output
and `status --json` set `cost_estimated`.

- **Wrong setting or deleted field.** Settings and `status` explain what to fix.
  Other providers can keep running until you restart the daemon. If the problem
  remains, msgvault starts without running any lookups. Fix it and restart the daemon.
- **Failed lookup.** msgvault tries again after `refresh_interval`.
- **Refused API key or empty balance.** msgvault tries again at the first
  scheduled run after an hour. Run a lookup for one person to try now.
- **Request limit used up.** Lookups resume after 00:00 UTC.
- **Not sent.** The outcome says which details are missing. Add them to the
  person's profile, or allow the provider to receive them.

## Stop lookups for a person or provider

To record an opt-out for all of a person's current identifiers, suppress the
person. This mode does not accept `--provider` or identifier metadata:

```bash
msgvault person enrichment suppress --person 7 --reason opt_out
```

The opt-out covers the person as well as those identifiers. It still applies
after their name, company, or address changes, and after you merge them with
another person. Lookups also stop when any identifier msgvault knows for a
person is suppressed, even if the request would not include it.

`--reason` accepts `opt_out` or `data_subject_request`. To suppress a single
identifier without putting its value in a command argument, provide it on
standard input:

```bash
msgvault person enrichment suppress --provider public-profile \
  --identifier-class email --reason opt_out < identifier.txt
```

The suppression history stores keyed digests instead of raw identifiers, and
msgvault checks suppression before making provider requests. Keep the
suppression key available even if enrichment is disabled: deleting a profile
with enrichment history needs it to record suppression for that person's
identifiers.

To stop a particular policy, revoke its fingerprint. To stop all currently
consented enrichment policies, pass `--all`:

```bash
msgvault person enrichment revoke <fingerprint>
msgvault person enrichment revoke --all
msgvault person enrichment status --json
```

Revocation stops future authorized lookups. It does not erase previously
returned facts or ask an external provider to delete information. To review
saved results, use `person facts evidence`, `claims`, and `decisions`.

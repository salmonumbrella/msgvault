<script lang="ts">
  import type {
    PeopleInferenceProfileSetting, PeopleInferenceSettingsResponse, PersonEnrichmentProviderSetting,
  } from '../../api/generated/models';
  import { PRESET_NAMES } from '../../settings/people-inference-controller.svelte';

  let { people, lookupsEnabled, lookupProviders }: {
    people: PeopleInferenceSettingsResponse;
    lookupsEnabled: boolean;
    lookupProviders: PersonEnrichmentProviderSetting[];
  } = $props();

  type Row = { feature: string; value: string; note?: string };

  const selected = $derived(people.configured_enabled ? people.profiles.find((profile) => profile.selected) : undefined);
  // The daemon keeps the profile it started with until it restarts.
  const restartDue = $derived(!people.running_enabled || people.running_fingerprint !== people.configured_fingerprint);

  function providerName(profile: PeopleInferenceProfileSetting): string {
    if (profile.preset_id === 'shared') return profile.supplier_label ?? 'Shared provider';
    return PRESET_NAMES[profile.preset_id ?? ''] ?? (profile.endpoint ? new URL(profile.endpoint).host : profile.protocol);
  }

  // Mirrors the daemon's own gates: every call needs the exact check and consent,
  // and archive text goes only to a profile that allows sensitive content.
  function blocker(profile: PeopleInferenceProfileSetting, needsConversation: boolean): string | undefined {
    if (profile.shared_offer_withdrawn) return `${profile.supplier_label} no longer offers this provider`;
    if (!profile.checked) return `${profile.name} hasn’t passed its check`;
    if (!profile.consent_active) return `${profile.name} isn’t allowed yet`;
    if (!profile.credential_configured) return `${profile.name} has no API key`;
    if (!profile.allow_sensitive) return 'Sensitive content is excluded';
    if (needsConversation && !profile.allowed_sources.includes('conversation_text')) return 'Conversation text is not allowed';
    return undefined;
  }

  function inUse(feature: string, profile: PeopleInferenceProfileSetting, state = ''): Row {
    const note = [state, restartDue ? 'Starts after a restart' : ''].filter(Boolean).join('. ');
    return { feature, value: `${profile.model} · ${providerName(profile)}`, note };
  }

  // Until it restarts, the daemon can still be on another profile than the one blocked here.
  function blocked(feature: string, ...notes: string[]): Row {
    if (people.running_enabled && restartDue && people.running_name !== people.configured_name) {
      notes.push(`The running daemon still uses ${people.running_name} until it restarts`);
    }
    return { feature, value: 'Not in use', note: notes.join('. ') };
  }

  function peopleRow(feature: string, on: boolean, needsConversation: boolean): Row {
    if (!on || !selected) return { feature, value: 'Off' };
    const reason = blocker(selected, needsConversation);
    return reason ? blocked(feature, reason) : inUse(feature, selected);
  }

  // Promises need their own consent on top of the profile's.
  function promisesRow(): Row {
    const feature = 'Promises in open loops';
    const allowed = people.commitment_consent_active;
    if (!people.commitments_enabled) return { feature, value: 'Off', note: allowed ? 'Allowed' : 'Not allowed' };
    const state = `On, ${allowed ? 'allowed' : 'not allowed'}`;
    if (!selected) return { feature, value: 'Not in use', note: `${state}. People sweep is off` };
    const reason = blocker(selected, true);
    if (!reason && allowed) return inUse(feature, selected, state);
    return blocked(feature, state, reason ?? 'Allow it with msgvault person provider consent --commitments');
  }

  function lookupsRow(): Row {
    const feature = 'Web lookups';
    const on = lookupsEnabled ? lookupProviders.filter((provider) => provider.enabled) : [];
    if (!on.length) return { feature, value: 'Off' };
    const name = (provider: PersonEnrichmentProviderSetting) => `${provider.name} (${provider.kind === 'exa' ? 'Exa' : 'SixtyFour'})`;
    const reason = (provider: PersonEnrichmentProviderSetting) => {
      if (provider.notice) return `${name(provider)}: ${provider.notice}`;
      if (!provider.consent_active) return `${name(provider)} isn’t allowed yet`;
      if (provider.credential?.configured === false) return `${name(provider)} has no API key`;
      return undefined;
    };
    const usable = on.filter((provider) => !reason(provider));
    if (!usable.length) return { feature, value: 'Not in use', note: on.map(reason).join('; ') };
    return { feature, value: usable.map(name).join(', ') };
  }

  const rows = $derived([
    peopleRow('Profile details from messages', true, false),
    peopleRow('Briefs', people.brief_enabled, true),
    promisesRow(),
    lookupsRow(),
  ]);
</script>

<dl>
  {#each rows as row (row.feature)}
    <div>
      <dt>{row.feature}</dt>
      <dd>{row.value}{#if row.note}{' '}<span>{row.note}</span>{/if}</dd>
    </div>
  {/each}
</dl>

<style>
  dl { display: grid; gap: var(--space-5); min-width: 0; margin: 0; font-size: var(--font-size-sm); overflow-wrap: anywhere; }
  /* The answer sits beside its feature, and under it on a phone. */
  dl div { display: flex; flex-wrap: wrap; gap: var(--space-tight) var(--space-5); }
  dt { flex: 0 0 13rem; color: var(--text-muted); }
  dd { flex: 1 1 14rem; min-width: 0; margin: 0; }
  dd span { display: block; color: var(--text-muted); font-size: var(--font-size-xs); }
</style>

import { render } from '@testing-library/svelte';
import { describe, expect, it } from 'vitest';
import type {
  PeopleInferenceProfileSetting, PeopleInferenceSettingsResponse, PersonEnrichmentProviderSetting,
} from '../../api/generated/models';
import ModelFeaturesList from './ModelFeaturesList.svelte';

const profile: PeopleInferenceProfileSetting = {
  name: 'local', protocol: 'openai_chat', model: 'model-one', endpoint: 'http://127.0.0.1:11434/v1',
  credential_source: 'none', credential_configured: true, checked: true, consent_active: true,
  fingerprint: 'fingerprint-local', selected: true, output_mode: 'strict_schema',
  allowed_sources: ['conversation_text'], source_since: '2025-01-01', allow_sensitive: true,
  retention_posture: 'No retention', training_posture: 'No training',
};
const people: PeopleInferenceSettingsResponse = {
  profiles: [profile], configured_name: 'local', configured_enabled: true, configured_fingerprint: 'fingerprint-local',
  running_name: 'local', running_enabled: true, running_fingerprint: 'fingerprint-local', pending_restart: false,
  brief_enabled: true, commitments_enabled: true, commitment_consent_active: true,
};
const lookup = { name: 'primary', kind: 'exa', enabled: true, consent_active: true } as PersonEnrichmentProviderSetting;

function rows(changes: Partial<PeopleInferenceSettingsResponse> = {},
  profileChanges: Partial<PeopleInferenceProfileSetting> = {}, lookupsEnabled = true,
  lookupProviders = [lookup]): Record<string, string> {
  const view = render(ModelFeaturesList, {
    people: { ...people, profiles: [{ ...profile, ...profileChanges }], ...changes },
    lookupsEnabled, lookupProviders,
  });
  const result = Object.fromEntries(Array.from(view.container.querySelectorAll('dl > div'), (row) =>
    [row.querySelector('dt')!.textContent!, row.querySelector('dd')!.textContent!.replace(/\s+/g, ' ').trim()]));
  view.unmount();
  return result;
}

describe('ModelFeaturesList', () => {
  it('names the model and provider of a profile in use, and says when a restart is still due', () => {
    expect(rows()).toEqual({
      'Profile details from messages': 'model-one · 127.0.0.1:11434',
      Briefs: 'model-one · 127.0.0.1:11434',
      'Promises in open loops': 'model-one · 127.0.0.1:11434 On, allowed',
      'Web lookups': 'primary (Exa)',
    });
    expect(rows({ running_enabled: false }).Briefs).toBe('model-one · 127.0.0.1:11434 Starts after a restart');
  });

  it('does not show a chosen provider that is not allowed as in use', () => {
    const result = rows({ commitment_consent_active: false }, { consent_active: false });
    expect(result['Profile details from messages']).toBe('Not in use local isn’t allowed yet');
    expect(result.Briefs).toBe('Not in use local isn’t allowed yet');
    expect(result['Promises in open loops']).toBe('Not in use On, not allowed. local isn’t allowed yet');
  });

  it('does not show a withdrawn shared offer as in use', () => {
    const result = rows({}, { preset_id: 'shared', supplier_label: 'Partner', shared_offer_withdrawn: true });
    expect(result.Briefs).toBe('Not in use Partner no longer offers this provider');
  });

  it('says promises are on but not allowed', () => {
    const result = rows({ commitment_consent_active: false });
    expect(result.Briefs).toBe('model-one · 127.0.0.1:11434');
    expect(result['Promises in open loops']).toBe(
      'Not in use On, not allowed. Allow it with msgvault person provider consent --commitments');
  });

  it('gives the reason archive policy keeps a feature from using the model', () => {
    expect(rows({}, { allow_sensitive: false })['Profile details from messages'])
      .toBe('Not in use Sensitive content is excluded');
    const meetingsOnly = rows({}, { allowed_sources: ['meeting_text'] });
    expect(meetingsOnly['Profile details from messages']).toBe('model-one · 127.0.0.1:11434');
    expect(meetingsOnly.Briefs).toBe('Not in use Conversation text is not allowed');
  });

  it('says Off for features that are off, web lookups included', () => {
    const result = rows({ brief_enabled: false, commitments_enabled: false }, {}, false);
    expect(result.Briefs).toBe('Off');
    expect(result['Web lookups']).toBe('Off');
    // Disabling revokes consent, so calls have stopped even while the daemon still runs.
    expect(rows({ configured_enabled: false })['Profile details from messages']).toBe('Off');
  });

  it('says whether promises are allowed when they or people sweep are off', () => {
    const promises = (changes: Partial<PeopleInferenceSettingsResponse>) => rows(changes)['Promises in open loops'];
    expect(promises({ commitments_enabled: false })).toBe('Off Allowed');
    expect(promises({ commitments_enabled: false, commitment_consent_active: false })).toBe('Off Not allowed');
    expect(promises({ configured_enabled: false })).toBe('Not in use On, allowed. People sweep is off');
    expect(promises({ configured_enabled: false, commitment_consent_active: false }))
      .toBe('Not in use On, not allowed. People sweep is off');
  });

  it('names the other profile the running daemon still uses on blocked rows', () => {
    const older = { running_name: 'older', running_fingerprint: 'fingerprint-older' };
    const still = 'The running daemon still uses older until it restarts';
    const result = rows({ ...older, commitment_consent_active: false }, { consent_active: false });
    expect(result['Profile details from messages']).toBe(`Not in use local isn’t allowed yet. ${still}`);
    expect(result.Briefs).toBe(`Not in use local isn’t allowed yet. ${still}`);
    expect(result['Promises in open loops']).toBe(`Not in use On, not allowed. local isn’t allowed yet. ${still}`);
    // The same profile with older settings, or a stopped daemon, is not another profile in use.
    for (const changes of [{ running_fingerprint: 'fingerprint-older' }, { ...older, running_enabled: false }]) {
      expect(rows(changes, { consent_active: false }).Briefs).toBe('Not in use local isn’t allowed yet');
    }
  });

  it('names only web lookup providers that are allowed and have a key', () => {
    const lookups = (...providers: Partial<PersonEnrichmentProviderSetting>[]) =>
      rows({}, {}, true, providers.map((changes) => ({ ...lookup, ...changes })))['Web lookups'];
    const noKey = { configured: false } as PersonEnrichmentProviderSetting['credential'];
    expect(lookups({ consent_active: false })).toBe('Not in use primary (Exa) isn’t allowed yet');
    expect(lookups({ credential: noKey })).toBe('Not in use primary (Exa) has no API key');
    expect(lookups({ notice: 'Rename it.' })).toBe('Not in use primary (Exa): Rename it.');
    const second = { name: 'second', kind: 'sixtyfour' as const };
    expect(lookups({ consent_active: false }, second)).toBe('second (SixtyFour)');
    expect(lookups({ consent_active: false }, { ...second, credential: noKey }))
      .toBe('Not in use primary (Exa) isn’t allowed yet; second (SixtyFour) has no API key');
  });
});

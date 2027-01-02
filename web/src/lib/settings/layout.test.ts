import { expect, it } from 'vitest';
import { layoutCategory } from './layout';
import type { SettingState, SettingGroupState } from './catalog';

it('keeps the Sources section description', () => {
  const settings = [{ key: 'sync.archive_remote_images', group: 'sources', section: 'email', kind: 'boolean' }] as SettingState[];
  const groups = [{ id: 'sources', label: 'Sources', description: '', sections: [{ id: 'email', label: 'Email', description: 'Senders can see when images load.' }] }] as SettingGroupState[];
  expect(layoutCategory('sources', settings, groups).blocks).toContainEqual({
    title: 'Email', description: 'Senders can see when images load.', rows: ['sync.archive_remote_images'],
  });
});

it('places rerank settings up front with the upload disclosure and keeps tuning in Advanced', () => {
  const disclosure = "Sends each reranked query and its top candidates' text to the configured provider. Semantic search must also be on.";
  const settings = [
    { key: 'vector.rerank.enabled', group: 'search', section: 'rerank', kind: 'boolean' },
    { key: 'vector.rerank.endpoint', group: 'search', section: 'rerank', kind: 'string' },
    { key: 'vector.rerank.model', group: 'search', section: 'rerank', kind: 'string' },
    { key: 'vector.rerank.api_key', group: 'search', section: 'rerank', kind: 'secret' },
    { key: 'vector.rerank.default', group: 'search', section: 'rerank', kind: 'boolean' },
    { key: 'vector.rerank.candidates', group: 'search', section: 'rerank', kind: 'integer' },
    { key: 'vector.rerank.api_key_env', group: 'search', section: 'rerank', kind: 'string', read_only: true },
  ] as SettingState[];
  const groups = [{
    id: 'search', label: 'Search', description: '',
    sections: [{ id: 'rerank', label: 'Search reranking', description: disclosure }],
  }] as SettingGroupState[];
  const layout = layoutCategory('search', settings, groups);
  expect(layout.blocks).toContainEqual({
    section: 'rerank',
    description: disclosure,
    rows: [
      'vector.rerank.enabled',
      ['vector.rerank.endpoint', 'vector.rerank.model'],
      'vector.rerank.api_key',
      'vector.rerank.default',
    ],
  });
  expect(layout.advanced.map(s => s.key)).toEqual(['vector.rerank.candidates']);
  expect(layout.config.map(s => s.key)).toEqual(['vector.rerank.api_key_env']);
});

it('puts backup settings on the Backups page with compression under Advanced', () => {
  const settings = [
    { key: 'backup.repo', group: 'archive', kind: 'string', read_only: true },
    { key: 'backup.schedule', group: 'archive', kind: 'string' },
    { key: 'backup.keep', group: 'archive', kind: 'integer' },
    { key: 'backup.zstd_level', group: 'archive', kind: 'integer' },
  ] as SettingState[];
  const layout = layoutCategory('backups', settings);
  expect(layout.blocks).toEqual([{ rows: [['backup.schedule', 'backup.keep']] }]);
  expect(layout.advanced.map(s => s.key)).toEqual(['backup.zstd_level']);
  expect(layout.config.map(s => s.key)).toEqual(['backup.repo']);
  expect(layoutCategory('advanced', settings).advanced).toEqual([]);
});

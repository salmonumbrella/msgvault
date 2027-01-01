import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { expect, it, onTestFinished } from 'vitest';
import { createAPIClient } from '../../api/client';
import { DirectoryController } from '../../directory/controller.svelte';
import PersonDetails from './PersonDetails.svelte';

it('shows one alert for an attributes failure', async () => {
  await renderDetails({ attributesFailure: true });
  expect(screen.getAllByRole('alert')).toHaveLength(1);
});

async function renderDetails(options: { attributesFailure?: boolean; personFailure?: boolean; personDeleted?: boolean; detailsFailure?: boolean } = {}) {
  const when = '2026-08-01T00:00:00Z';
  const person = { id: 7, revision: 1, display_name: 'Example Person', participant_ids: [], vcard_uid: 'example-7', created_at: when, updated_at: when };
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (options.personDeleted && /^\/api\/v1\/people\/7(?:\/|$)/.test(path)) return Response.json({ error: 'person_profile_not_found', message: 'Person profile not found' }, { status: 404 });
    if (path === '/api/v1/people/7') return options.personFailure ? Response.json({ error: 'unavailable', message: 'Saved profile unavailable' }, { status: 503 }) : Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/profile')) return options.detailsFailure ? Response.json({ message: 'Structured profile unavailable' }, { status: 503 }) : Response.json(emptyProfile(person), { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/contact-state')) return options.detailsFailure ? Response.json({ message: 'Contact state unavailable' }, { status: 503 }) : Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: false });
    if (path.endsWith('/attributes')) return options.attributesFailure ? Response.json({ message: 'Attributes unavailable' }, { status: 503 }) : Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    return Response.json({});
  });
  const directory = new DirectoryController(client);
  await directory.loadSelection(7);
  const view = render(PersonDetails, { directory, personID: 7 });
  onTestFinished(() => { view.unmount(); directory.destroy(); });
}

it('shows one alert when the person was deleted', async () => {
  await renderDetails({ personDeleted: true });
  expect(screen.getAllByRole('alert')).toHaveLength(1);
  const notice = within(screen.getByRole('alert'));
  expect(notice.getByText("This person isn't in your archive anymore.")).toBeDefined();
  expect(notice.queryByRole('button', { name: 'Retry' })).toBeNull();
});

it('shows profile failure details and recovers through Retry', async () => {
  const options = { detailsFailure: true, personFailure: true };
  await renderDetails(options);
  const notice = within(screen.getByRole('alert'));
  expect(notice.getByText("Couldn't load these details.")).toBeDefined();
  await fireEvent.click(notice.getByText('Details'));
  expect(notice.getByText('Saved profile unavailable Structured profile unavailable Contact state unavailable')).toBeDefined();
  options.detailsFailure = false; options.personFailure = false;
  await fireEvent.click(notice.getByRole('button', { name: 'Retry' }));
  await waitFor(() => expect(screen.queryByText("Couldn't load these details.")).toBeNull());
});

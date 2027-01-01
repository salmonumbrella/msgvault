import { render } from '@testing-library/svelte';
import { expect, it } from 'vitest';
import MatchedText from './MatchedText.svelte';

it('marks only server matches and displays markup and entities literally', () => {
  const { container } = render(MatchedText, { segments: [
    { text: '<b>', match: false }, { text: 'Lisbon &amp;', match: true }, { text: '</b>', match: false },
  ] });
  expect(container.textContent).toBe('<b>Lisbon &amp;</b>');
  expect(container.querySelector('b')).toBeNull();
  expect(Array.from(container.querySelectorAll('mark'), mark => mark.textContent)).toEqual(['Lisbon &amp;']);
});

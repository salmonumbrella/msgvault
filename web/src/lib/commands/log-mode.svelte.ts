import { todayStr, type PaletteCommand } from '@kenn-io/kit-ui';
import { untrack } from 'svelte';
import type { APIClient } from '../api/client';
import { createDayEntry } from '../api/generated/api/api';
import { errorMessage } from '../api/session.svelte';
import { savingNotes } from '../components/notes/NoteComposer.svelte';
import { ask } from './ask';
import { logLine, searchLogPeople, type LogPage } from './log-line';
import { notice, personRow, uniquelyNamed, type PalettePerson, type PersonCommand } from './people-palette';
import type { Outcome } from './pickers';

interface Host {
  client: APIClient;
  query: () => string;
  setQuery: (query: string) => void;
  recent: () => PalettePerson[];
}

/** The palette's `> name note` line. Construct it while the component initializes. */
export class LogMode {
  /** The text after `>`, while the line is a note. */
  private readonly line = $derived.by(() => {
    const query = this.host.query();
    return query.startsWith('>') ? query.slice(1) : undefined;
  });
  private chosen = $state.raw<PalettePerson>();
  /** The last name search's outcome. `pages` is missing when it failed. */
  private found = $state.raw<{ search: string; pages?: LogPage[] }>();
  /** The line Escape has already asked about. */
  private asked = $state('');
  private readonly parsed = $derived.by(() => {
    if (this.line === undefined) return undefined;
    const parsed = logLine(this.line, this.found?.pages, this.chosen);
    // A choice from Recent searched no names, and the note may finish a longer one.
    return parsed.person && parsed.body && !this.found?.pages ? { search: this.line, people: [], body: '' } : parsed;
  });
  // Derived on its own: an effect reading `parsed` would ask again on every answer, a failed one included.
  private readonly unsearched = $derived(this.parsed?.search);

  constructor(private readonly host: Host) {
    $effect(() => {
      const query = host.query();
      untrack(() => {
        if (query !== this.asked) this.asked = '';
        // Changing the name forgets the choice, even if it is typed again later.
        if (this.chosen && logLine(this.line ?? '', [], this.chosen).person !== this.chosen) this.chosen = undefined;
        if (!this.line?.trim()) this.found = undefined;
      });
    });
    $effect(() => {
      const search = this.unsearched;
      if (!search) return;
      const previous = untrack(() => this.found?.pages);
      return ask(
        (signal) => searchLogPeople(host.client, search, signal, previous),
        (pages) => (this.found = { search, pages }),
      );
    });
  }

  get active(): boolean {
    return this.line !== undefined;
  }

  get discarding(): boolean {
    return !!this.asked && this.asked === this.host.query();
  }

  get loading(): boolean {
    const search = this.parsed?.search;
    return !!search && search !== this.found?.search;
  }

  get rows(): PaletteCommand[] {
    if (!this.parsed) return [];
    if (!this.line!.trim()) {
      // Nothing tells two recent namesakes apart, so they are chosen from the search.
      const recent = uniquelyNamed(this.host.recent()).slice(0, 3).map((person) => this.candidate(person, 'Recent'));
      return recent.length ? recent : [notice('Type a name, then the note')];
    }
    const stale = !!this.parsed.search;
    let shown = this.parsed;
    if (stale) {
      if (!this.found) return [];
      if (!this.found.pages) return this.found.search === shown.search ? [notice("Couldn't search people")] : [];
      // Rows for earlier text stay listed but disabled, so Enter cannot act on a guess.
      shown = logLine(this.found.search, this.found.pages);
    }
    const { person, body, people } = shown;
    if (!person) {
      if (!people.length) return stale ? [] : [notice('No person has this name')];
      return people.map((candidate) => ({ ...this.candidate(candidate, 'People'), disabled: stale }));
    }
    if (!body.trim()) return [notice(`Type a note for ${person.label}`)];
    return [{
      // The ID stays the candidate's, so a choice that leaves the line as it was keeps the highlight.
      ...this.candidate(person, 'People'),
      label: `Log for ${person.label}: ${body.trim()}`,
      section: undefined,
      disabled: stale || savingNotes.has(person.id),
    }];
  }

  private candidate(person: PalettePerson, section: 'People' | 'Recent'): PersonCommand {
    return { ...personRow(person, section), id: `log:${person.id}`, actions: undefined, keepOpen: true };
  }

  /** Whether Enter saves the note, rather than choosing a name. */
  get ready(): boolean {
    return !!this.parsed?.person;
  }

  /** Runs a row about `person`: saves their note, or types their name. */
  async run(person: PalettePerson): Promise<Outcome | undefined> {
    if (this.ready) return this.save();
    this.choose(person);
  }

  /** Types the chosen person's name over the name part, keeping any note. */
  private choose(person: PalettePerson): void {
    this.chosen = person;
    this.host.setQuery(`> ${person.label} ${this.parsed?.body ?? ''}`);
  }

  private async save(): Promise<Outcome | undefined> {
    const { person, body } = this.parsed ?? {};
    const text = body?.trim();
    if (!person || !text || savingNotes.has(person.id)) return;
    const sent = this.host.query();
    // An open person page reads its notes again when this save ends.
    savingNotes.add(person.id);
    try {
      const { data, error } = await createDayEntry(
        { date: todayStr() }, { kind: 'note', body: text, person_ids: [person.id] }, this.host.client,
      );
      if (!data) throw new Error(errorMessage(error, "Couldn't save the note"));
      if (this.host.query() === sent) {
        this.chosen = undefined;
        this.host.setQuery('> ');
      }
      return { message: `Note saved for ${person.label}` };
    } finally {
      savingNotes.delete(person.id);
    }
  }

  /** Whether Escape may drop the text: a typed note is asked about once. */
  mayClear(text: string): boolean {
    if (!this.active || !text.slice(1).trim() || this.asked === text) return true;
    this.asked = text;
    return false;
  }
}

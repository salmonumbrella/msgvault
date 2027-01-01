import type { Component } from 'svelte';
import Activity from '@lucide/svelte/icons/activity';
import CalendarDays from '@lucide/svelte/icons/calendar-days';
import Inbox from '@lucide/svelte/icons/inbox';
import Paperclip from '@lucide/svelte/icons/paperclip';
import Plug from '@lucide/svelte/icons/plug';
import Settings from '@lucide/svelte/icons/settings';
import Trash2 from '@lucide/svelte/icons/trash-2';
import Users from '@lucide/svelte/icons/users';

import type { ExploreURLState, ExploreWorkspace } from '../../explore/models';

export interface NavigationItem {
  id: ExploreWorkspace;
  label: string;
  icon: Component;
}

export const SIDEBAR_COLLAPSED_KEY = 'msgvault.sidebar.collapsed';

/** The places a user goes to. Saved views nest under Messages and Files. */
export const NAVIGATION_ITEMS: NavigationItem[] = [
  { id: 'pulse', label: 'Pulse', icon: Activity },
  { id: 'everything', label: 'Messages', icon: Inbox },
  { id: 'timeline', label: 'Timeline', icon: CalendarDays },
  { id: 'relationships', label: 'People', icon: Users },
  { id: 'files', label: 'Files', icon: Paperclip },
  { id: 'sources', label: 'Sources', icon: Plug },
];

export const DELETIONS_ITEM: NavigationItem = { id: 'deletions', label: 'Staged deletions', icon: Trash2 };

export const SETTINGS_ITEM: NavigationItem = { id: 'settings', label: 'Settings', icon: Settings };

export function workspaceLabel(id: ExploreWorkspace): string {
  if (id === 'deletions') return 'Staged deletions';
  return [...NAVIGATION_ITEMS, SETTINGS_ITEM].find((item) => item.id === id)?.label ?? 'msgvault';
}

function peopleDestination() {
  return {
    workspace: 'relationships' as const,
    query: '',
    relationshipFacet: 'people' as const,
    relationshipTarget: null,
    directoryPersonID: null,
    peopleDuplicates: false,
    relationshipFiles: false,
    relationshipShowAll: false,
    relationshipCadence: '' as const,
    relationshipDueWithinDays: null,
    analysisTarget: null,
    selectedIdentifier: null,
    selectedRow: null,
    activeRow: null,
    conversationAnchor: null,
    scrollAnchor: null,
  };
}

export function relationshipDestination(participantID: number) {
  return { ...peopleDestination(), relationshipTarget: `cluster:${participantID}` };
}

export function cadenceDestination(cadence: Exclude<ExploreURLState['relationshipCadence'], ''>) {
  return {
    ...peopleDestination(),
    relationshipCadence: cadence,
    relationshipSort: 'closest' as const,
    relationshipShowAll: true,
    relationshipSaved: false,
    filters: [],
    identityQuery: '',
    directoryQuery: '',
    directoryContactState: '',
    directoryCategory: '',
    directoryOrganization: '',
    directoryPrimaryChannel: '',
    directoryLastContactAfter: '',
    directoryLastContactBefore: '',
  };
}

export function tasksSettingsDestination() {
  return {
    workspace: 'settings' as const,
    settingsCategory: 'tasks' as const,
    settingsAuthority: '' as const,
    selectedRow: null,
    conversationAnchor: null,
  };
}

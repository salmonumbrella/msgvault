<script lang="ts">
  import { untrack, type ComponentProps } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { TimelineController } from '../../timeline/controller.svelte';
  import TimelineWorkspace from '../timeline/TimelineWorkspace.svelte';

  type Props = Pick<ComponentProps<typeof TimelineWorkspace>,
    'onOpenDay' | 'onOpenMessage' | 'onOpenConversation' | 'onOpenPerson' | 'onOpenMeeting'
  > & {
    client: APIClient;
    reference: string;
    name: string;
  };

  let { client, reference, name, ...navigation }: Props = $props();

  // The page keys this component by reference and activity revision.
  const controller = new TimelineController(untrack(() => client));
  controller.tab = 'person';
  controller.personRef = untrack(() => reference);
</script>

<TimelineWorkspace {controller} embedded personName={name} {...navigation} />

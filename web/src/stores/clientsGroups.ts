import { defineStore } from "pinia";
import { shallowRef } from "vue";
import { useApi } from "@/api";
import { useRequest } from "@/api/requestState";
import {
  addUserGroupMember,
  createUserGroup,
  deleteUserGroup,
  getUserGroup,
  listUserGroups,
  removeUserGroupMember,
  renameUserGroup,
  type UserGroup,
} from "@/features/clients/api";
import { resetOnUserChange } from "./userScoped";

function byName(a: UserGroup, b: UserGroup): number {
  return a.name.localeCompare(b.name, undefined, { sensitivity: "base" }) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
}

/**
 * User groups (G47.4) that client rules can be scoped to, and the members of
 * the group being edited. Membership changes apply to the member's next
 * request on the server.
 */
export const useUserGroupsStore = defineStore("clientsGroups", () => {
  const { client } = useApi();
  const groups = shallowRef<readonly UserGroup[]>([]);
  /** The group whose members are shown, with its member IDs. */
  const selected = shallowRef<UserGroup | null>(null);
  const pending = shallowRef<ReadonlySet<string>>(new Set());

  const request = useRequest(
    async () => {
      groups.value = [...(await listUserGroups(client))].sort(byName);
      return groups.value;
    },
    (data) => data.length === 0,
  );

  function setPending(id: string, on: boolean) {
    const next = new Set(pending.value);
    if (on) {
      next.add(id);
    } else {
      next.delete(id);
    }
    pending.value = next;
  }

  async function withPending<T>(id: string, work: () => Promise<T>): Promise<T> {
    setPending(id, true);
    try {
      return await work();
    } finally {
      setPending(id, false);
    }
  }

  /** Replaces a group in the list; a member change also refreshes the selection. */
  function put(group: UserGroup) {
    const summary: UserGroup = { ...group };
    delete summary.members;
    groups.value = [...groups.value.filter((entry) => entry.id !== group.id), summary].sort(byName);
    if (selected.value?.id === group.id) {
      selected.value = { ...selected.value, ...summary, members: selected.value.members };
    }
  }

  /** Loads the request's groups once; later calls reuse them. */
  async function ensure(): Promise<void> {
    if (request.state.value.status === "idle") {
      await request.run();
    }
  }

  /** Creates a group and reloads the list, which may have been empty. */
  async function create(name: string): Promise<UserGroup> {
    const group = await createUserGroup(client, name);
    put(group);
    await request.run();
    return group;
  }

  function rename(id: string, name: string): Promise<UserGroup> {
    return withPending(id, async () => {
      const group = await renameUserGroup(client, id, name);
      put(group);
      return group;
    });
  }

  function remove(id: string): Promise<void> {
    return withPending(id, async () => {
      await deleteUserGroup(client, id);
      groups.value = groups.value.filter((entry) => entry.id !== id);
      if (selected.value?.id === id) {
        selected.value = null;
      }
      await request.run();
    });
  }

  async function select(id: string | null): Promise<void> {
    if (id === null) {
      selected.value = null;
      return;
    }
    selected.value = await withPending(id, () => getUserGroup(client, id));
  }

  function addMember(id: string, userId: string): Promise<void> {
    return withPending(id, async () => {
      put(await addUserGroupMember(client, id, userId));
      if (selected.value?.id === id && !(selected.value.members ?? []).includes(userId)) {
        selected.value = { ...selected.value, members: [...(selected.value.members ?? []), userId].sort() };
      }
    });
  }

  function removeMember(id: string, userId: string): Promise<void> {
    return withPending(id, async () => {
      put(await removeUserGroupMember(client, id, userId));
      if (selected.value?.id === id) {
        selected.value = { ...selected.value, members: (selected.value.members ?? []).filter((entry) => entry !== userId) };
      }
    });
  }

  function reset() {
    groups.value = [];
    selected.value = null;
    pending.value = new Set();
    request.reset();
  }

  resetOnUserChange(reset);

  return { groups, selected, pending, state: request.state, load: request.run, ensure, create, rename, remove, select, addMember, removeMember, reset };
});

<script setup lang="ts">
import { computed, nextTick, onMounted, shallowRef } from "vue";
import { useI18n } from "vue-i18n";
import RequestStatus from "@/components/ui/RequestStatus.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiConfirmButton from "@/components/ui/UiConfirmButton.vue";
import UiEmptyState from "@/components/ui/UiEmptyState.vue";
import UiSelectField from "@/components/ui/UiSelectField.vue";
import UiSkeleton from "@/components/ui/UiSkeleton.vue";
import UiTextField from "@/components/ui/UiTextField.vue";
import { errorMessageKey } from "@/features/errors/messages";
import { useUserGroupsStore } from "@/stores/clientsGroups";
import { useToastStore } from "@/stores/toasts";
import { useUsersStore } from "@/stores/users";
import type { UserGroup } from "./api";
import { asApiError } from "./labels";

// User groups (G47.4): named sets of accounts client rules can be scoped to.
// Creating, renaming, deleting and changing members are audited on the
// server; a group a rule is scoped to cannot be deleted (409
// user_group_in_use), and membership changes apply on the member's next
// request.
const { t } = useI18n();
const store = useUserGroupsStore();
const users = useUsersStore();
const toasts = useToastStore();
const draft = shallowRef("");
const renaming = shallowRef<string | null>(null);
const renameDraft = shallowRef("");
const adding = shallowRef("");
const creating = shallowRef(false);

onMounted(() => {
  void store.load();
  if (users.state.status === "idle") {
    void users.load();
  }
});

function userName(id: string): string {
  const user = users.users.find((entry) => entry.id === id);
  return user === undefined ? id : user.displayName || user.name;
}

/** Accounts that can still join the selected group (live, not yet members). */
const candidates = computed(() => {
  const members = new Set(store.selected?.members ?? []);
  return users.users
    .filter((user) => user.deletedAt === undefined && !members.has(user.id))
    .map((user) => ({ value: user.id, label: user.displayName || user.name }));
});

async function run(work: () => Promise<unknown>, success: string, params: Record<string, string | number> = {}): Promise<boolean> {
  try {
    await work();
    toasts.push(success, "success", params);
    return true;
  } catch (error: unknown) {
    toasts.push(errorMessageKey(asApiError(error)), "danger");
    return false;
  }
}

async function create() {
  const name = draft.value.trim();
  if (name === "") {
    return;
  }
  creating.value = true;
  if (await run(() => store.create(name), "clients.groups.created", { name })) {
    draft.value = "";
  }
  creating.value = false;
}

async function startRename(group: UserGroup) {
  renaming.value = group.id;
  renameDraft.value = group.name;
  await nextTick();
  document.querySelector<HTMLInputElement>(`#group-${group.id} input`)?.focus();
}

async function rename(group: UserGroup) {
  const name = renameDraft.value.trim();
  if (name !== "" && (await run(() => store.rename(group.id, name), "clients.groups.renamed", { name }))) {
    renaming.value = null;
  }
}

async function toggleMembers(group: UserGroup) {
  adding.value = "";
  try {
    await store.select(store.selected?.id === group.id ? null : group.id);
  } catch (error: unknown) {
    toasts.push(errorMessageKey(asApiError(error)), "danger");
  }
}

async function addMember() {
  const group = store.selected;
  if (group === null || adding.value === "") {
    return;
  }
  const userId = adding.value;
  if (await run(() => store.addMember(group.id, userId), "clients.groups.memberAdded", { name: userName(userId) })) {
    adding.value = "";
  }
}
</script>

<template>
  <section class="jl-cc-card" aria-labelledby="clients-groups-title">
    <h2 id="clients-groups-title">{{ t("clients.groups.title") }}</h2>
    <p class="jl-cc-muted">{{ t("clients.groups.hint") }}</p>
    <form class="jl-cc-actions" @submit.prevent="create">
      <UiTextField v-model="draft" :label="t('clients.groups.name')" :maxlength="128" />
      <UiButton type="submit" :busy="creating" :disabled="draft.trim() === ''">{{ t("clients.groups.create") }}</UiButton>
    </form>
    <RequestStatus :state="store.state" @retry="store.load">
      <template #loading>
        <UiSkeleton v-for="n in 2" :key="n" shape="block" />
      </template>
      <template #empty>
        <UiEmptyState :title="t('clients.groups.empty')" />
      </template>
      <template #default>
        <ul class="jl-known">
          <li v-for="group in store.groups" :id="`group-${group.id}`" :key="group.id" class="jl-known__item">
            <form v-if="renaming === group.id" class="jl-cc-actions" @submit.prevent="rename(group)">
              <UiTextField v-model="renameDraft" :label="t('clients.groups.name')" :maxlength="128" />
              <UiButton type="submit" :busy="store.pending.has(group.id)">{{ t("common.save") }}</UiButton>
              <UiButton variant="secondary" @click="renaming = null">{{ t("common.cancel") }}</UiButton>
            </form>
            <p v-else class="jl-known__name">
              <span :id="`group-name-${group.id}`">{{ group.name }}</span>
              <span class="jl-cc-muted"> {{ t("clients.groups.members", { count: group.memberCount }) }}</span>
            </p>
            <div class="jl-cc-actions">
              <UiButton
                variant="secondary"
                :aria-expanded="store.selected?.id === group.id ? 'true' : 'false'"
                :aria-describedby="`group-name-${group.id}`"
                @click="toggleMembers(group)"
              >
                {{ store.selected?.id === group.id ? t("clients.groups.hideMembers") : t("clients.groups.showMembers") }}
              </UiButton>
              <UiButton variant="ghost" :aria-describedby="`group-name-${group.id}`" @click="startRename(group)">{{ t("clients.groups.rename") }}</UiButton>
              <UiConfirmButton
                :label="t('common.delete')"
                :confirm-label="t('clients.groups.deleteConfirm')"
                :prompt="t('clients.groups.deletePrompt', { name: group.name })"
                :busy="store.pending.has(group.id)"
                @confirm="run(() => store.remove(group.id), 'clients.groups.deleted', { name: group.name })"
              />
            </div>
            <div v-if="store.selected?.id === group.id" class="jl-cc-fieldset">
              <p v-if="(store.selected.members ?? []).length === 0" class="jl-cc-muted">{{ t("clients.groups.noMembers") }}</p>
              <ul v-else class="jl-cc-members">
                <li v-for="member in store.selected.members" :key="member">
                  <span :id="`group-member-${group.id}-${member}`">{{ userName(member) }}</span>
                  <UiButton
                    variant="ghost"
                    :busy="store.pending.has(group.id)"
                    :aria-describedby="`group-member-${group.id}-${member}`"
                    @click="run(() => store.removeMember(group.id, member), 'clients.groups.memberRemoved', { name: userName(member) })"
                  >
                    {{ t("clients.groups.removeMember") }}
                  </UiButton>
                </li>
              </ul>
              <form class="jl-cc-actions" @submit.prevent="addMember">
                <UiSelectField v-model="adding" :label="t('clients.groups.addMember')" :options="[{ value: '', label: '—' }, ...candidates]" />
                <UiButton type="submit" :busy="store.pending.has(group.id)" :disabled="adding === ''">{{ t("clients.groups.add") }}</UiButton>
              </form>
              <UiButton v-if="users.nextCursor !== ''" variant="ghost" @click="users.loadMore()">{{ t("clients.ruleForm.scopeMoreUsers") }}</UiButton>
            </div>
          </li>
        </ul>
      </template>
    </RequestStatus>
  </section>
</template>

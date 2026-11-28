<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef, useTemplateRef } from "vue";
import { useI18n } from "vue-i18n";
import type { ApiError } from "@/api/errors";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiCheckbox from "@/components/ui/UiCheckbox.vue";
import UiSelectField from "@/components/ui/UiSelectField.vue";
import UiTextField from "@/components/ui/UiTextField.vue";
import { errorMessageKey } from "@/features/errors/messages";
import { useClientRulesStore } from "@/stores/clientsRules";
import { useUserGroupsStore } from "@/stores/clientsGroups";
import { useLibrariesStore } from "@/stores/libraries";
import { useUsersStore } from "@/stores/users";
import {
  isObserving,
  libraryScopeAllowed,
  type ClientRule,
  type ClientRuleInput,
  type RuleAction,
  type RuleDimension,
  type RuleIntent,
  type RuleMatch,
  type RuleScopeKind,
} from "./api";
import { asApiError, clientKindKeys, dimensionKeys, intentKeys, matchKeys, ruleActionKeys, scopeKeys } from "./labels";

// Creates or edits one rule, including its scope (G47.4): global, users,
// user groups, libraries or the server-issued client kind. The form has no
// time window editor; an existing rule's window is sent back unchanged so
// saving here never drops it.
const props = defineProps<{ rule: ClientRule | null }>();
const emit = defineEmits<{ saved: [rule: ClientRule]; cancel: [] }>();
const { t } = useI18n();
const store = useClientRulesStore();
const libraries = useLibrariesStore();
const users = useUsersStore();
const groups = useUserGroupsStore();
const root = useTemplateRef<HTMLElement>("root");

interface FormState {
  dimension: string;
  header: string;
  match: string;
  pattern: string;
  action: string;
  intent: string;
  priority: string;
  caseFold: boolean;
  enabled: boolean;
  note: string;
  requests: string;
  periodSeconds: string;
  libraries: string[];
  scopeKind: RuleScopeKind;
  scopeValues: string[];
}

const source = props.rule;
const form = reactive<FormState>({
  dimension: source?.dimension ?? "user_agent",
  header: source?.header ?? "",
  match: source?.match ?? "exact",
  pattern: source?.pattern ?? "",
  action: source?.action ?? "observe",
  intent: source?.intent ?? "deny",
  priority: String(source?.priority ?? 0),
  caseFold: source?.caseFold ?? false,
  enabled: source?.enabled ?? true,
  note: source?.note ?? "",
  requests: String(source?.rateLimit?.requests ?? 60),
  periodSeconds: String(source?.rateLimit?.periodSeconds ?? 60),
  libraries: [...(source?.libraries ?? [])],
  scopeKind: source?.scopeKind ?? "global",
  scopeValues: [...(source?.scopeValues ?? [])],
});
const submitted = shallowRef(false);
const saving = shallowRef(false);
const serverError = shallowRef<ApiError | null>(null);
const keepsWindow = source?.window !== undefined;

function options<K extends string>(keys: Readonly<Record<K, string>>) {
  return (Object.keys(keys) as K[]).map((value) => ({ value, label: t(keys[value]) }));
}

const dimensionOptions = computed(() => options(dimensionKeys));
const matchOptions = computed(() => options(matchKeys));
const actionOptions = computed(() => options(ruleActionKeys));
const intentOptions = computed(() => options(intentKeys));
const scopeOptions = computed(() => options(scopeKeys));

const observing = computed(() => isObserving({ action: form.action as RuleAction }));
const limited = computed(() => form.action === "rate_limit" || (observing.value && form.intent === "rate_limit"));
const restricting = computed(() => form.action === "restrict_libraries" || (observing.value && form.intent === "restrict_libraries"));

/** Every library, plus chosen IDs the list no longer has (shown by ID). */
const libraryChoices = computed(() => {
  const known = libraries.libraries.map((library) => ({ id: library.id, name: library.name }));
  const missing = form.libraries.filter((id) => !known.some((library) => library.id === id)).map((id) => ({ id, name: id }));
  return [...known, ...missing];
});

function toggleLibrary(id: string, on: boolean) {
  form.libraries = on ? [...form.libraries.filter((entry) => entry !== id), id] : form.libraries.filter((entry) => entry !== id);
}

/** The values the chosen scope offers, plus chosen IDs no list has (shown by ID). */
const scopeChoices = computed(() => {
  let known: { id: string; name: string }[];
  switch (form.scopeKind) {
    case "user":
      known = users.users.map((user) => ({ id: user.id, name: user.displayName || user.name }));
      break;
    case "user_group":
      known = groups.groups.map((group) => ({ id: group.id, name: group.name }));
      break;
    case "library":
      known = libraries.libraries.map((library) => ({ id: library.id, name: library.name }));
      break;
    case "client_kind":
      known = (["web", "native"] as const).map((kind) => ({ id: kind, name: t(clientKindKeys[kind]) }));
      break;
    default:
      return [];
  }
  const missing = form.scopeValues.filter((id) => !known.some((entry) => entry.id === id)).map((id) => ({ id, name: id }));
  return [...known, ...missing];
});

function toggleScopeValue(id: string, on: boolean) {
  form.scopeValues = on ? [...form.scopeValues.filter((entry) => entry !== id), id] : form.scopeValues.filter((entry) => entry !== id);
}

function loadScopeChoices(kind: RuleScopeKind) {
  if (kind === "user" && users.state.status === "idle") {
    void users.load();
  } else if (kind === "user_group") {
    void groups.ensure();
  } else if (kind === "library") {
    void libraries.ensureAll();
  }
}

function changeScope(kind: string) {
  const next = kind as RuleScopeKind;
  if (next !== form.scopeKind) {
    form.scopeKind = next;
    form.scopeValues = [];
  }
  loadScopeChoices(next);
}

function integer(value: string, min: number, max: number): number | null {
  if (!/^-?\d+$/.test(value.trim())) {
    return null;
  }
  const n = Number(value.trim());
  return Number.isSafeInteger(n) && n >= min && n <= max ? n : null;
}

const errors = computed(() => {
  const range = (min: number, max: number) => t("clients.ruleForm.integer", { min, max });
  return {
    header: form.dimension === "header" && form.header.trim() === "" ? t("clients.ruleForm.required") : null,
    pattern: form.match !== "absent" && form.pattern === "" ? t("clients.ruleForm.required") : null,
    priority: integer(form.priority, -1000000, 1000000) === null ? range(-1000000, 1000000) : null,
    requests: limited.value && integer(form.requests, 1, 1000000) === null ? range(1, 1000000) : null,
    periodSeconds: limited.value && integer(form.periodSeconds, 1, 86400) === null ? range(1, 86400) : null,
    libraries: restricting.value && form.libraries.length === 0 ? t("clients.ruleForm.librariesRequired") : null,
    scope:
      form.scopeKind !== "global" && form.scopeValues.length === 0
        ? t("clients.ruleForm.scopeRequired")
        : form.scopeKind === "library" && !libraryScopeAllowed({ action: form.action as RuleAction, intent: form.intent as RuleIntent })
          ? t("clients.ruleForm.libraryScopeDeny")
          : null,
  };
});
const valid = computed(() => Object.values(errors.value).every((message) => message === null));
const shown = (message: string | null) => (submitted.value ? message : null);

function input(): ClientRuleInput {
  const body: ClientRuleInput = {
    dimension: form.dimension as RuleDimension,
    match: form.match as RuleMatch,
    pattern: form.match === "absent" ? "" : form.pattern,
    action: form.action as RuleAction,
    priority: integer(form.priority, -1000000, 1000000) ?? 0,
    caseFold: form.caseFold,
    enabled: form.enabled,
    note: form.note,
    scopeKind: form.scopeKind,
    scopeValues: form.scopeKind === "global" ? [] : [...form.scopeValues],
  };
  if (form.dimension === "header") {
    body.header = form.header.trim();
  }
  if (observing.value) {
    body.intent = form.intent as RuleIntent;
  }
  if (limited.value) {
    body.rateLimit = { requests: integer(form.requests, 1, 1000000) ?? 1, periodSeconds: integer(form.periodSeconds, 1, 86400) ?? 1 };
  }
  if (restricting.value) {
    body.libraries = [...form.libraries];
  }
  if (source?.window !== undefined) {
    body.window = source.window;
  }
  return body;
}

function serverMessage(error: ApiError): string {
  if (error.code === "invalid_request") {
    return t("clients.ruleForm.invalid");
  }
  if (error.code === "conflict") {
    return t("clients.ruleForm.limit");
  }
  return t(errorMessageKey(error));
}

async function submit() {
  submitted.value = true;
  serverError.value = null;
  if (!valid.value) {
    root.value?.querySelector<HTMLElement>("[aria-invalid='true']")?.focus();
    return;
  }
  saving.value = true;
  try {
    const rule = source === null ? await store.create(input()) : await store.update(source.id, input());
    emit("saved", rule);
  } catch (error: unknown) {
    serverError.value = asApiError(error);
  } finally {
    saving.value = false;
  }
}

onMounted(() => {
  root.value?.querySelector<HTMLElement>("h3")?.focus();
  void libraries.ensureAll();
  loadScopeChoices(form.scopeKind);
});
</script>

<template>
  <form ref="root" class="jl-cc-card jl-cc-form" aria-labelledby="clients-rule-form-title" novalidate @submit.prevent="submit">
    <h3 id="clients-rule-form-title" tabindex="-1">
      {{ rule === null ? t("clients.ruleForm.createTitle") : t("clients.ruleForm.editTitle") }}
    </h3>
    <p v-if="keepsWindow" class="jl-cc-muted">{{ t("clients.ruleForm.windowKept") }}</p>
    <div class="jl-cc-grid">
      <UiSelectField v-model="form.dimension" :label="t('clients.ruleForm.dimension')" :options="dimensionOptions" :hint="t('clients.ruleForm.dimensionHint')" />
      <UiTextField
        v-if="form.dimension === 'header'"
        v-model="form.header"
        :label="t('clients.ruleForm.header')"
        :maxlength="256"
        required
        :error="shown(errors.header)"
      />
      <UiSelectField v-model="form.match" :label="t('clients.ruleForm.match')" :options="matchOptions" :hint="t('clients.ruleForm.matchHint')" />
      <UiTextField
        v-if="form.match !== 'absent'"
        v-model="form.pattern"
        :label="t('clients.ruleForm.pattern')"
        :maxlength="1024"
        required
        :error="shown(errors.pattern)"
      />
      <UiSelectField v-model="form.action" :label="t('clients.ruleForm.action')" :options="actionOptions" :hint="t('clients.ruleForm.actionHint')" />
      <UiSelectField
        v-if="observing"
        v-model="form.intent"
        :label="t('clients.ruleForm.intent')"
        :options="intentOptions"
        :hint="t('clients.ruleForm.intentHint')"
      />
      <template v-if="limited">
        <UiTextField v-model="form.requests" :label="t('clients.ruleForm.rateRequests')" inputmode="numeric" required :error="shown(errors.requests)" />
        <UiTextField
          v-model="form.periodSeconds"
          :label="t('clients.ruleForm.ratePeriod')"
          inputmode="numeric"
          required
          :error="shown(errors.periodSeconds)"
        />
      </template>
      <fieldset v-if="restricting" class="jl-cc-fieldset jl-cc-wide" :aria-describedby="shown(errors.libraries) ? 'clients-rule-libraries-error' : undefined">
        <legend>{{ t("clients.ruleForm.libraries") }}</legend>
        <p class="jl-cc-muted">{{ t("clients.ruleForm.librariesHint") }}</p>
        <UiCheckbox
          v-for="library in libraryChoices"
          :key="library.id"
          :model-value="form.libraries.includes(library.id)"
          :label="library.name"
          @update:model-value="toggleLibrary(library.id, $event)"
        />
        <p v-if="libraryChoices.length === 0" class="jl-cc-muted">{{ t("clients.ruleForm.librariesEmpty") }}</p>
        <p v-if="shown(errors.libraries)" id="clients-rule-libraries-error" class="jl-cc-error" role="alert">{{ errors.libraries }}</p>
      </fieldset>
      <UiSelectField
        :model-value="form.scopeKind"
        :label="t('clients.ruleForm.scope')"
        :options="scopeOptions"
        :hint="t('clients.ruleForm.scopeHint')"
        @update:model-value="changeScope"
      />
      <fieldset
        v-if="form.scopeKind !== 'global'"
        class="jl-cc-fieldset jl-cc-wide"
        :aria-describedby="shown(errors.scope) ? 'clients-rule-scope-error' : undefined"
      >
        <legend>{{ t(scopeKeys[form.scopeKind]) }}</legend>
        <p v-if="form.scopeKind === 'library'" class="jl-cc-muted">{{ t("clients.ruleForm.scopeLibraryHint") }}</p>
        <p v-else-if="form.scopeKind === 'user_group'" class="jl-cc-muted">{{ t("clients.ruleForm.scopeGroupHint") }}</p>
        <UiCheckbox
          v-for="choice in scopeChoices"
          :key="choice.id"
          :model-value="form.scopeValues.includes(choice.id)"
          :label="choice.name"
          @update:model-value="toggleScopeValue(choice.id, $event)"
        />
        <p v-if="scopeChoices.length === 0" class="jl-cc-muted">{{ t("clients.ruleForm.scopeEmpty") }}</p>
        <UiButton v-if="form.scopeKind === 'user' && users.nextCursor !== ''" variant="ghost" @click="users.loadMore()">
          {{ t("clients.ruleForm.scopeMoreUsers") }}
        </UiButton>
        <p v-if="shown(errors.scope)" id="clients-rule-scope-error" class="jl-cc-error" role="alert">{{ errors.scope }}</p>
      </fieldset>
      <UiTextField
        v-model="form.priority"
        :label="t('clients.ruleForm.priority')"
        inputmode="numeric"
        :hint="t('clients.ruleForm.priorityHint')"
        :error="shown(errors.priority)"
      />
      <UiTextField v-model="form.note" :label="t('clients.ruleForm.note')" :maxlength="2048" />
    </div>
    <UiCheckbox v-model="form.caseFold" :label="t('clients.ruleForm.caseFold')" />
    <UiCheckbox v-model="form.enabled" :label="t('clients.ruleForm.enabled')" />
    <UiAlert v-if="serverError" tone="danger">
      <p>{{ serverMessage(serverError) }}</p>
      <p v-if="serverError.traceId" class="jl-cc-code">{{ t("errors.traceId", { id: serverError.traceId }) }}</p>
    </UiAlert>
    <div class="jl-cc-actions">
      <UiButton type="submit" :busy="saving">
        {{ rule === null ? t("clients.ruleForm.submitCreate") : t("clients.ruleForm.submitUpdate") }}
      </UiButton>
      <UiButton variant="secondary" :disabled="saving" @click="emit('cancel')">{{ t("common.cancel") }}</UiButton>
    </div>
  </form>
</template>

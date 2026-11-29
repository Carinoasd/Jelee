<script setup lang="ts">
import { computed, nextTick, shallowRef, useId, useTemplateRef } from "vue";
import { useI18n } from "vue-i18n";
import { useApi } from "@/api";
import { ApiError, networkError } from "@/api/errors";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiBadge from "@/components/ui/UiBadge.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiCheckbox from "@/components/ui/UiCheckbox.vue";
import UiErrorState from "@/components/ui/UiErrorState.vue";
import { useToastStore } from "@/stores/toasts";
import { getItemMetadata, saveItemMetadata, type ItemMetadata, type MetadataFieldName } from "./api";
import { fieldByteLimit, fieldProblem, longFields, metadataEdits, metadataFieldNames, metadataForm, type MetadataForm } from "./forms";
import { fieldKey, fieldSourceKey, libraryErrorKey, problemKey } from "./labels";
import "./libraryAdmin.css";

// Manual metadata of an item for administrators (G14.6): the text fields
// with their source and field lock. A manual edit and a lock win over NFO
// and automatic scraping. Nothing is read until the editor is opened, so the
// detail page costs no extra request; only changed fields are sent.
const props = defineProps<{ itemId: string }>();
const emit = defineEmits<{ changed: [] }>();
const { t } = useI18n();
const { client } = useApi();
const toasts = useToastStore();
const baseId = useId();

const open = shallowRef(false);
const stored = shallowRef<ItemMetadata | null>(null);
const form = shallowRef<MetadataForm | null>(null);
const loadError = shallowRef<ApiError | null>(null);
const busy = shallowRef(false);
const submitted = shallowRef(false);
const conflict = shallowRef(false);
const nothing = shallowRef(false);
const heading = useTemplateRef<HTMLElement>("heading");

function failure(error: unknown): ApiError {
  return error instanceof ApiError ? error : networkError(error);
}

async function load(): Promise<void> {
  loadError.value = null;
  try {
    const metadata = await getItemMetadata(client, props.itemId);
    stored.value = metadata;
    form.value = metadataForm(metadata.fields);
    submitted.value = false;
  } catch (error: unknown) {
    loadError.value = failure(error);
  }
}

async function toggle(): Promise<void> {
  open.value = !open.value;
  if (open.value && stored.value === null) {
    await load();
  }
  if (open.value) {
    await nextTick();
    heading.value?.focus();
  }
}

function sourceOf(name: MetadataFieldName) {
  return stored.value?.fields.find((field) => field.field === name)?.source ?? null;
}

const edits = computed(() => (stored.value === null || form.value === null ? [] : metadataEdits(stored.value.fields, form.value)));
const problems = computed(() => {
  const found = new Map<MetadataFieldName, string>();
  for (const edit of edits.value) {
    const problem = edit.value === undefined ? null : fieldProblem(edit.field, edit.value);
    if (problem !== null) {
      found.set(edit.field, problem === "tooLong" ? t(problemKey[problem], { max: fieldByteLimit(edit.field) }) : t(problemKey[problem]));
    }
  }
  return found;
});

function setValue(name: MetadataFieldName, value: string): void {
  if (form.value !== null) {
    form.value = { ...form.value, [name]: { ...form.value[name], value } };
  }
}

function setLocked(name: MetadataFieldName, locked: boolean): void {
  if (form.value !== null) {
    form.value = { ...form.value, [name]: { ...form.value[name], locked } };
  }
}

async function save(): Promise<void> {
  submitted.value = true;
  conflict.value = false;
  nothing.value = false;
  const metadata = stored.value;
  if (metadata === null || problems.value.size > 0) {
    return;
  }
  if (edits.value.length === 0) {
    nothing.value = true;
    return;
  }
  busy.value = true;
  try {
    const saved = await saveItemMetadata(client, props.itemId, metadata.revision, edits.value);
    stored.value = saved;
    form.value = metadataForm(saved.fields);
    submitted.value = false;
    toasts.push("libraryAdmin.metadata.saved", "success");
    emit("changed");
  } catch (error: unknown) {
    const problem = failure(error);
    if (problem.status === 409) {
      // Someone else saved first: show what is stored now.
      conflict.value = true;
      await load();
    } else {
      toasts.push(libraryErrorKey(problem), "danger");
    }
  } finally {
    busy.value = false;
  }
}

function reset(): void {
  if (stored.value !== null) {
    form.value = metadataForm(stored.value.fields);
    submitted.value = false;
    nothing.value = false;
  }
}
</script>

<template>
  <section class="jl-libcard" :aria-labelledby="baseId + '-heading'">
    <h2 :id="baseId + '-heading'" ref="heading" tabindex="-1">{{ t("libraryAdmin.metadata.title") }}</h2>
    <p class="jl-libcard__muted">{{ t("libraryAdmin.metadata.intro") }}</p>
    <div>
      <UiButton variant="secondary" :aria-expanded="open" :aria-controls="baseId + '-form'" @click="toggle">
        {{ open ? t("libraryAdmin.metadata.close") : t("libraryAdmin.metadata.open") }}
      </UiButton>
    </div>
    <div v-if="open" :id="baseId + '-form'">
      <UiErrorState v-if="loadError" :error="loadError" @retry="load" />
      <form v-else-if="form && stored" class="jl-libcard__form" novalidate @submit.prevent="save">
        <UiAlert v-if="conflict" tone="danger">{{ t("libraryAdmin.conflict") }}</UiAlert>
        <div v-for="name in metadataFieldNames" :key="name" class="jl-libcard__field" :data-field="name">
          <label :for="`${baseId}-field-${name}`">{{ t(fieldKey[name]) }}</label>
          <textarea
            v-if="longFields.has(name)"
            :id="`${baseId}-field-${name}`"
            :value="form[name].value"
            :aria-invalid="submitted && problems.has(name) ? 'true' : undefined"
            :aria-describedby="submitted && problems.has(name) ? `${baseId}-field-${name}-error` : undefined"
            @input="setValue(name, ($event.target as HTMLTextAreaElement).value)"
          />
          <input
            v-else
            :id="`${baseId}-field-${name}`"
            :type="name === 'date' ? 'date' : 'text'"
            :value="form[name].value"
            :aria-invalid="submitted && problems.has(name) ? 'true' : undefined"
            :aria-describedby="submitted && problems.has(name) ? `${baseId}-field-${name}-error` : undefined"
            @input="setValue(name, ($event.target as HTMLInputElement).value)"
          />
          <p v-if="submitted && problems.has(name)" :id="`${baseId}-field-${name}-error`" class="jl-libcard__error">{{ problems.get(name) }}</p>
          <div class="jl-libcard__field-meta">
            <UiCheckbox :model-value="form[name].locked" :label="t('libraryAdmin.metadata.lock', { field: t(fieldKey[name]) })" @update:model-value="(value: boolean) => setLocked(name, value)" />
            <UiBadge v-if="sourceOf(name)" :tone="sourceOf(name) === 'manual' ? 'accent' : 'neutral'">{{ t(fieldSourceKey[sourceOf(name) ?? "existing"]) }}</UiBadge>
          </div>
        </div>
        <p v-if="nothing" class="jl-libcard__muted" role="status">{{ t("libraryAdmin.metadata.nothing") }}</p>
        <div class="jl-libcard__actions">
          <UiButton type="submit" :busy="busy">{{ t("common.save") }}</UiButton>
          <UiButton variant="ghost" @click="reset">{{ t("libraryAdmin.metadata.reset") }}</UiButton>
        </div>
      </form>
      <p v-else role="status">{{ t("common.loading") }}</p>
    </div>
  </section>
</template>

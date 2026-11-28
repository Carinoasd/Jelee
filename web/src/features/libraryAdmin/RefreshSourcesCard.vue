<script setup lang="ts">
import { computed, onMounted, shallowRef } from "vue";
import { useI18n } from "vue-i18n";
import { useApi } from "@/api";
import { ApiError, networkError } from "@/api/errors";
import { useRequest } from "@/api/requestState";
import RequestStatus from "@/components/ui/RequestStatus.vue";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiCheckbox from "@/components/ui/UiCheckbox.vue";
import UiReorderList from "@/components/ui/UiReorderList.vue";
import UiSelectField from "@/components/ui/UiSelectField.vue";
import { useToastStore } from "@/stores/toasts";
import "./libraryAdmin.css";
import { getRefreshSettings, saveRefreshSettings, type AutoApply, type RefreshSettings, type RefreshSource } from "./api";
import { chosenIds, moveChoice, orderedChoices, refreshSourceIds, sourcesError, toggleChoice, type OrderedChoice } from "./forms";
import { autoApplyKey, libraryErrorKey, sourceKey } from "./labels";

// Automatic metadata refresh and its ordered sources (G14.1, G13.6): local
// NFO identifiers first, then providers. TMDB is the only provider; a
// fallback provider appears in this list once the server registers one.
const props = defineProps<{ libraryId: string }>();
const { t } = useI18n();
const { client } = useApi();
const toasts = useToastStore();

const autoApplyIds = ["high", "medium", "never"] as const satisfies readonly AutoApply[];
const auto = shallowRef(false);
const autoApply = shallowRef<AutoApply>("high");
const sources = shallowRef<OrderedChoice<RefreshSource>[]>([]);
const busy = shallowRef(false);
const submitted = shallowRef(false);

function fill(stored: RefreshSettings): RefreshSettings {
  auto.value = stored.auto;
  autoApply.value = stored.autoApply;
  sources.value = orderedChoices(stored.sources, refreshSourceIds);
  submitted.value = false;
  return stored;
}

const request = useRequest(async () => fill(await getRefreshSettings(client, props.libraryId)));
onMounted(() => {
  void request.run();
});
// Without a TMDB key the server answers 503 metadata_unavailable: say so instead of a generic error.
const unavailable = computed(() => request.state.value.status === "error" && request.state.value.error.code === "metadata_unavailable");

const autoApplyOptions = computed(() => autoApplyIds.map((value) => ({ value, label: t(autoApplyKey[value]) })));
const autoApplyModel = computed({
  get: () => autoApply.value,
  set: (value: string) => {
    const found = autoApplyIds.find((candidate) => candidate === value);
    if (found !== undefined) {
      autoApply.value = found;
    }
  },
});
const sourceItems = computed(() => sources.value.map((choice) => ({ id: choice.id, label: t(sourceKey[choice.id]), visible: choice.visible })));
const sourcesProblem = computed(() => (submitted.value ? sourcesError(chosenIds(sources.value)) : null));

async function save(): Promise<void> {
  submitted.value = true;
  const chosen = chosenIds(sources.value);
  if (sourcesError(chosen) !== null) {
    return;
  }
  busy.value = true;
  try {
    fill(await saveRefreshSettings(client, props.libraryId, { auto: auto.value, autoApply: autoApply.value, sources: chosen }));
    toasts.push("libraryAdmin.saved", "success");
  } catch (error: unknown) {
    toasts.push(libraryErrorKey(error instanceof ApiError ? error : networkError(error)), "danger");
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="jl-libcard" aria-labelledby="library-sources-title">
    <h2 id="library-sources-title">{{ t("libraryAdmin.sources.title") }}</h2>
    <p class="jl-libcard__muted">{{ t("libraryAdmin.sources.intro") }}</p>
    <UiAlert v-if="unavailable" tone="info">{{ t("libraryAdmin.errors.unavailable") }}</UiAlert>
    <RequestStatus v-else :state="request.state.value" @retry="request.run">
      <template #default>
        <form class="jl-libcard__form" novalidate @submit.prevent="save">
          <UiCheckbox v-model="auto" :label="t('libraryAdmin.sources.auto')" :hint="t('libraryAdmin.sources.autoHint')" />
          <UiSelectField v-model="autoApplyModel" :label="t('libraryAdmin.sources.autoApply')" :options="autoApplyOptions" />
          <fieldset class="jl-libcard__fieldset">
            <legend>{{ t("libraryAdmin.sources.order") }}</legend>
            <p class="jl-libcard__muted">{{ t("libraryAdmin.sources.orderHint") }}</p>
            <UiReorderList
              :items="sourceItems"
              :label="t('libraryAdmin.sources.order')"
              toggleable
              @move="(from: number, to: number) => (sources = moveChoice(sources, from, to))"
              @toggle="(id: string, visible: boolean) => (sources = toggleChoice(sources, id, visible))"
            />
            <p v-if="sourcesProblem" class="jl-libcard__error" role="alert">{{ t("libraryAdmin.errors.sourcesRemote") }}</p>
          </fieldset>
          <div>
            <UiButton type="submit" :busy="busy">{{ t("common.save") }}</UiButton>
          </div>
        </form>
      </template>
    </RequestStatus>
  </section>
</template>


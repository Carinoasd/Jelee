<script setup lang="ts">
import { computed, onMounted, shallowRef } from "vue";
import { useI18n } from "vue-i18n";
import { useApi } from "@/api";
import { ApiError, networkError } from "@/api/errors";
import { useRequest } from "@/api/requestState";
import RequestStatus from "@/components/ui/RequestStatus.vue";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiReorderList from "@/components/ui/UiReorderList.vue";
import UiSelectField from "@/components/ui/UiSelectField.vue";
import { supportedLocales } from "@/i18n/locales";
import { useToastStore } from "@/stores/toasts";
import "./libraryAdmin.css";
import { getMetadataPreferences, saveMetadataPreferences, type ImageLanguage, type MetadataLanguage, type MetadataPreferences } from "./api";
import { chosenIds, imageLanguageIds, imageLanguagesError, moveChoice, orderedChoices, toggleChoice, type OrderedChoice } from "./forms";
import { imageLanguageKey, libraryErrorKey, localeKey } from "./labels";

// TMDB request language and ordered image languages of a library (G14.5).
// Both are saved together under the library's revision; a stale revision
// answers 409 and the card reloads what is stored.
const props = defineProps<{ libraryId: string }>();
const { t } = useI18n();
const { client } = useApi();
const toasts = useToastStore();

const language = shallowRef<MetadataLanguage>("zh-CN");
const images = shallowRef<OrderedChoice<ImageLanguage>[]>([]);
const revision = shallowRef(0);
const busy = shallowRef(false);
const submitted = shallowRef(false);
const conflict = shallowRef(false);

function fill(stored: MetadataPreferences): MetadataPreferences {
  language.value = stored.language;
  images.value = orderedChoices(stored.imageLanguages, imageLanguageIds);
  revision.value = stored.revision;
  submitted.value = false;
  return stored;
}

const request = useRequest(async () => fill(await getMetadataPreferences(client, props.libraryId)));
onMounted(() => {
  void request.run();
});
// Without a TMDB key the server answers 503 metadata_unavailable: say so instead of a generic error.
const unavailable = computed(() => request.state.value.status === "error" && request.state.value.error.code === "metadata_unavailable");

const languageOptions = computed(() => supportedLocales.map((value) => ({ value, label: t(localeKey[value]) })));
const languageModel = computed({
  get: () => language.value,
  set: (value: string) => {
    const found = supportedLocales.find((candidate) => candidate === value);
    if (found !== undefined) {
      language.value = found;
    }
  },
});
const imageItems = computed(() => images.value.map((choice) => ({ id: choice.id, label: t(imageLanguageKey[choice.id]), visible: choice.visible })));
const imagesProblem = computed(() => (submitted.value ? imageLanguagesError(chosenIds(images.value)) : null));

async function save(): Promise<void> {
  submitted.value = true;
  conflict.value = false;
  const chosen = chosenIds(images.value);
  if (imageLanguagesError(chosen) !== null) {
    return;
  }
  busy.value = true;
  try {
    fill(await saveMetadataPreferences(client, props.libraryId, { language: language.value, imageLanguages: chosen, expectedRevision: revision.value }));
    toasts.push("libraryAdmin.saved", "success");
  } catch (error: unknown) {
    const failure = error instanceof ApiError ? error : networkError(error);
    if (failure.status === 409) {
      conflict.value = true;
      await request.run();
    } else {
      toasts.push(libraryErrorKey(failure), "danger");
    }
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="jl-libcard" aria-labelledby="library-language-title">
    <h2 id="library-language-title">{{ t("libraryAdmin.language.title") }}</h2>
    <p class="jl-libcard__muted">{{ t("libraryAdmin.language.intro") }}</p>
    <UiAlert v-if="conflict" tone="danger">{{ t("libraryAdmin.conflict") }}</UiAlert>
    <UiAlert v-if="unavailable" tone="info">{{ t("libraryAdmin.errors.unavailable") }}</UiAlert>
    <RequestStatus v-else :state="request.state.value" @retry="request.run">
      <template #default>
        <form class="jl-libcard__form" novalidate @submit.prevent="save">
          <UiSelectField v-model="languageModel" :label="t('libraryAdmin.language.text')" :options="languageOptions" :hint="t('libraryAdmin.language.textHint')" />
          <fieldset class="jl-libcard__fieldset">
            <legend>{{ t("libraryAdmin.language.images") }}</legend>
            <p class="jl-libcard__muted">{{ t("libraryAdmin.language.imagesHint") }}</p>
            <UiReorderList
              :items="imageItems"
              :label="t('libraryAdmin.language.images')"
              toggleable
              @move="(from: number, to: number) => (images = moveChoice(images, from, to))"
              @toggle="(id: string, visible: boolean) => (images = toggleChoice(images, id, visible))"
            />
            <p v-if="imagesProblem" class="jl-libcard__error" role="alert">{{ t("libraryAdmin.errors.imageLanguagesEmpty") }}</p>
          </fieldset>
          <div>
            <UiButton type="submit" :busy="busy">{{ t("common.save") }}</UiButton>
          </div>
        </form>
      </template>
    </RequestStatus>
  </section>
</template>


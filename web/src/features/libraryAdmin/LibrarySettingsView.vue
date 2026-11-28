<script setup lang="ts">
import { computed, onMounted } from "vue";
import { useI18n } from "vue-i18n";
import { useLibrariesStore } from "@/stores/libraries";
import MetadataLanguageCard from "./MetadataLanguageCard.vue";
import RefreshSourcesCard from "./RefreshSourcesCard.vue";

// Metadata settings of one library (G14.1, G14.5). Each card reads and saves
// on its own, so one unavailable part (no TMDB key) leaves the other usable.
const props = defineProps<{ libraryId: string }>();
const { t } = useI18n();
const libraries = useLibrariesStore();

onMounted(() => {
  void libraries.ensureAll();
});
const name = computed(() => libraries.find(props.libraryId)?.name ?? "");
</script>

<template>
  <section class="jl-libsettings" aria-labelledby="libsettings-title">
    <nav class="jl-libsettings__crumbs" :aria-label="t('common.breadcrumbs')">
      <RouterLink :to="{ name: 'admin-libraries' }">{{ t("libraryAdmin.title") }}</RouterLink>
    </nav>
    <h1 id="libsettings-title" tabindex="-1">{{ name === "" ? t("libraryAdmin.settingsTitle") : t("libraryAdmin.settingsOf", { name }) }}</h1>
    <MetadataLanguageCard :key="'l' + libraryId" :library-id="libraryId" />
    <RefreshSourcesCard :key="'s' + libraryId" :library-id="libraryId" />
  </section>
</template>

<style scoped>
.jl-libsettings {
  display: grid;
  gap: var(--jl-space-6);
  max-width: 720px;
}

.jl-libsettings h1 {
  margin: 0;
}

.jl-libsettings__crumbs a {
  display: inline-flex;
  align-items: center;
  min-height: var(--jl-touch-target);
}
</style>

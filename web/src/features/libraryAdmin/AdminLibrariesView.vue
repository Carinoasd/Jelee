<script setup lang="ts">
import { onMounted } from "vue";
import { useI18n } from "vue-i18n";
import RequestStatus from "@/components/ui/RequestStatus.vue";
import UiEmptyState from "@/components/ui/UiEmptyState.vue";
import { useLibrariesStore } from "@/stores/libraries";

// Administration entry to the per-library metadata settings (G14.1, G14.5).
// Libraries themselves are registered with the command line (docs/jobs-api.md).
const { t } = useI18n();
const libraries = useLibrariesStore();

onMounted(() => {
  void libraries.ensureAll();
});
</script>

<template>
  <section class="jl-libadmin" aria-labelledby="libadmin-title">
    <h1 id="libadmin-title" tabindex="-1">{{ t("libraryAdmin.title") }}</h1>
    <p class="jl-libadmin__muted">{{ t("libraryAdmin.intro") }}</p>
    <RequestStatus :state="libraries.state" @retry="libraries.ensureAll">
      <template #empty>
        <UiEmptyState :title="t('libraryAdmin.empty')" />
      </template>
      <template #default>
        <ul class="jl-libadmin__list">
          <li v-for="library in libraries.libraries" :key="library.id">
            <RouterLink :to="{ name: 'admin-libraries-settings', params: { libraryId: library.id } }">{{ library.name }}</RouterLink>
          </li>
        </ul>
      </template>
    </RequestStatus>
  </section>
</template>

<style scoped>
.jl-libadmin {
  display: grid;
  gap: var(--jl-space-4);
}

.jl-libadmin h1 {
  margin: 0;
}

.jl-libadmin__muted {
  margin: 0;
  color: var(--jl-color-text-muted);
  font-size: var(--jl-font-size-sm);
}

.jl-libadmin__list {
  display: grid;
  gap: var(--jl-space-1);
  margin: 0;
  padding: 0;
  list-style: none;
}

.jl-libadmin__list a {
  display: flex;
  align-items: center;
  min-height: var(--jl-touch-target);
  padding: 0 var(--jl-space-3);
  border: 1px solid var(--jl-color-border);
  border-radius: var(--jl-radius-md);
  background: var(--jl-color-surface);
}
</style>

<script setup lang="ts">
import { computed, onMounted, shallowRef } from "vue";
import { useI18n } from "vue-i18n";
import { useRoute } from "vue-router";
import { useApi } from "@/api";
import { readDevMode } from "@/features/devmode/api";

// Shell of the administration pages: a section navigation and the child
// view. Reaching it already required an administrator (route meta.admin);
// every request below is authorized again by the server (G35.2).
const { t } = useI18n();
const route = useRoute();
const sections = [
  { name: "admin-users", key: "admin.nav.users" },
  { name: "admin-access", key: "admin.nav.access" },
  { name: "admin-clients", key: "admin.nav.clients" },
  { name: "admin-shares", key: "admin.nav.shares" },
  { name: "admin-webhooks", key: "admin.nav.webhooks" },
  { name: "admin-stats", key: "admin.nav.stats" },
  { name: "admin-libraries", key: "admin.nav.libraries" },
  { name: "admin-jobs", key: "admin.nav.jobs" },
  { name: "admin-plugins", key: "admin.nav.plugins" },
  { name: "admin-appearance", key: "admin.nav.appearance" },
] as const;

/** Subpages named "<section>-..." (such as admin-access-network) keep their section marked. */
function within(name: string): boolean {
  return typeof route.name === "string" && route.name.startsWith(name + "-");
}
// The API console (G49.4) is offered only while developer mode is on; the
// route guard and the console itself check again with the server.
const { client } = useApi();
const devMode = shallowRef(false);
onMounted(async () => {
  devMode.value = (await readDevMode(client)).active;
});
const links = computed(() => (devMode.value ? [...sections, { name: "admin-dev-console", key: "admin.nav.devConsole" } as const] : sections));
</script>

<template>
  <div class="jl-admin">
    <nav class="jl-admin__nav" :aria-label="t('admin.navigation')">
      <RouterLink
        v-for="section in links"
        :key="section.name"
        :to="{ name: section.name }"
        :class="{ 'router-link-active': within(section.name) }"
      >
        {{ t(section.key) }}
      </RouterLink>
    </nav>
    <div class="jl-admin__content">
      <RouterView />
    </div>
  </div>
</template>

<style scoped>
.jl-admin {
  display: grid;
  gap: var(--jl-space-6);
}

.jl-admin__nav {
  display: flex;
  flex-wrap: wrap;
  gap: var(--jl-space-1);
  border-bottom: 1px solid var(--jl-color-border);
}

/* The touch target is 44 px in both directions and in both densities
   (G33.6); the minimum width matters for short labels with the tighter
   padding below. */
.jl-admin__nav a {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: var(--jl-touch-target);
  min-height: var(--jl-touch-target);
  padding: 0 var(--jl-space-3);
  color: var(--jl-color-text);
  text-decoration: none;
}

.jl-admin__nav a.router-link-active {
  color: var(--jl-color-primary);
  font-weight: 600;
  box-shadow: inset 0 -2px 0 var(--jl-color-primary);
}

.jl-admin__content {
  min-width: 0;
}

/* From tablet width up the section links are spaced tighter, so that in the
   1200 px content column all ten stay on one row whichever section is active
   (G34.5). With the phone spacing they needed 1165-1179 px of the 1168 px
   row and the bold label of the active section pushed the last link onto a
   second row on most pages. Phones keep the roomier spacing and wrap as
   before. In the compact density --jl-space-2 is 4 px, which would leave a
   short label such as "Jobs" 41 px wide without the minimum width above. */
@media (min-width: 40.0625rem) {
  .jl-admin__nav {
    gap: 0;
  }

  .jl-admin__nav a {
    padding: 0 var(--jl-space-2);
  }
}
</style>

import { useSyncExternalStore } from 'react';

// One shared one-second clock. Only components that show a time subscribe, so a
// tick re-renders those components and not the whole page.
let now = Date.now();
const listeners = new Set<() => void>();
setInterval(() => { now = Date.now(); listeners.forEach(l => l()); }, 1000);

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

// step: the coarsest time the caller needs, in ms. It re-renders only when the time
// rounded down to step changes.
export function useNow(step?: number) {
  return useSyncExternalStore(subscribe, () => step ? now - (now % step) : now);
}

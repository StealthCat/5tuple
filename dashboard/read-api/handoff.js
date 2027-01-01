// One per live shell. Only an opaque reference crosses the history boundary.
const FlowHandoff = (() => {
  'use strict';
  const narrow = (filter, key, value) => ({ ...filter, [key]: [value] });
  function widen(filter, key) { const { [key]: gone, ...rest } = filter; return rest; }

  function memory(random = () => crypto.getRandomValues(new Uint32Array(4)).join('-')) {
    const kept = new Map();
    return {
      keep(value) {
        const id = random();
        kept.set(id, structuredClone(value));
        return id;
      },
      find: id => structuredClone(kept.get(id) ?? null),
      clear: () => kept.clear()
    };
  }

  function create(stack = history, random) {
    const saved = memory(random), listeners = new Set();
    const blank = () => ({ filter: {}, source: null, device: null, reason: '', lost: false });
    let current = blank();
    const get = () => structuredClone(current);
    function write(replace) {
      const state = { ...stack.state, flowFilter: saved.keep(current) };
      stack[replace ? 'replaceState' : 'pushState'](state, '');
    }
    function set({ filter = {}, source = null, device = null, reason = '' }, { replace = false } = {}) {
      current = structuredClone({ filter, source, device, reason, lost: false });
      write(replace);
    }
    function restore() {
      const id = stack.state?.flowFilter;
      if (id === undefined) write(true); // New shell navigation inherits the last selection.
      else current = saved.find(id) ?? { ...blank(), lost: true };
      return get();
    }
    function clear() {
      saved.clear();
      current = blank();
      for (const stop of listeners) stop();
    }
    function onClear(stop) { listeners.add(stop); return () => listeners.delete(stop); }
    return { get, set, restore, clear, onClear };
  }
  return { create, memory, narrow, widen };
})();
if (typeof module !== 'undefined') module.exports = FlowHandoff;

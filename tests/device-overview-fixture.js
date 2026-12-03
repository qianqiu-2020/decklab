'use strict';

// Exercise the directory controller with simulated form changes. The browser
// tests mount the shipped Preact components and drive their real controls.
module.exports = {
  mount(byId, onChange) {
    const controls = {query: byId('device-search'), filter: byId('device-filter'), sort: byId('device-sort')};
    for (const [name, input] of Object.entries(controls)) {
      input.addEventListener(name === 'query' ? 'input' : 'change', () => onChange({[name]: input.value}));
    }
    return view => {
      for (const [name, input] of Object.entries(controls)) input.value = view[name];
      byId('count-online').textContent = String(view.online);
      byId('count-history').textContent = String(view.offline);
      byId('count-pending').textContent = String(view.pending);
    };
  },
};

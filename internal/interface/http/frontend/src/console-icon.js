// One stroke weight and viewBox for navigation, controls and resource types.
const paths = {
  overview: 'M3 3h7v8H3z M14 3h7v5h-7z M3 15h7v6H3z M14 12h7v9h-7z',
  machines: 'M3 4h18v6H3z M3 14h18v6H3z M6 7h1m-1 10h1',
  agents: 'M2 12h5l3-9 4 18 3-9h5',
  clusters: 'M9 2h6v5H9z M2 16h7v6H2z M15 16h7v6h-7z M12 7v5M5.5 16v-4h13v4',
  automation: 'M3 11a9 9 0 0 1 16-5l2 3m0-6v6h-6M21 13a9 9 0 0 1-16 5l-2-3m0 6v-6h6',
  packages: 'M3 7l9-5 9 5v10l-9 5-9-5z M3 7l9 5 9-5M12 12v10M7.5 4.5l9 5',
  alerts: 'M4 17h16l-2-4V9a6 6 0 1 0-12 0v4z M10 20q2 3 4 0',
  'ai-automation': 'M10 4Q9 12 2 13q7 1 8 9 1-8 8-9-7-1-8-9zM19 2v6m-3-3h6',
  tasks: 'M8 5H4v16h16V5h-4M9 3h6v4H9z M8 14l3 3 5-6',
  manager: 'M2 4h20v16H2z M6 9l3 3-3 3m6 0h5',
  accounts: 'M16 8a4 4 0 1 1-8 0 4 4 0 1 1 8 0M4 21a8 6 0 0 1 16 0',
  manual: 'M12 6q-4-3-10-1v15q6-2 10 1 4-3 10-1V5q-6-2-10 1v15',
  'api-docs': 'M7 6l-6 6 6 6m10-12 6 6-6 6M14 3l-4 18',
  database: 'M3 6a9 4 0 1 0 18 0 9 4 0 1 0-18 0v12a9 4 0 0 0 18 0V6M3 12a9 4 0 0 0 18 0',
  search: 'M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0m-2 5 6 6',
  menu: 'M3 6h18M3 12h18M3 18h18',
  close: 'M5 5l14 14M19 5 5 19',
  lock: 'M5 10h14v11H5z M8 10V7a4 4 0 1 1 8 0v3m-4 5v2',
  eye: 'M2 12Q12-3 22 12 12 27 2 12z M15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0',
  hidden: 'M3 3l18 18M4 9l-2 3q6 9 14 6M9 6q7-3 13 6l-2 3',
  shield: 'M12 2l9 4v5q0 7-9 11-9-4-9-11V6z M8 12l3 3 5-6'
}
export default {
  props: { name: String },
  setup: () => ({ paths }),
  template: `<svg class="console-icon" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round"><path :d="paths[name]"/></svg>`
}

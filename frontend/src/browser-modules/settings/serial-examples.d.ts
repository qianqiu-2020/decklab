// esbuild bundles the same examples used by the collector's integration tests.
// Keep them out of tsc's emitted tree (the examples live outside frontend/src).
declare module '*/serial-drivers/board.json' {
  const profile: import('./serial-profile').Profile;
  export default profile;
}
declare module '*/serial-drivers/relay.json' {
  const profile: import('./serial-profile').Profile;
  export default profile;
}
declare module '*/serial-drivers/meter.json' {
  const profile: import('./serial-profile').Profile;
  export default profile;
}

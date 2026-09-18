// Ambient types for A-Frame (ships no TypeScript types) and its JSX custom
// elements. Global script file: merges with React 18's global JSX namespace
// (see web/tsconfig.json "include": ["src"]).
declare module 'aframe'
declare module 'aframe-stereo-component'
declare module 'xbvr-aframe-umd'

declare namespace JSX {
  interface IntrinsicElements {
    'a-scene': any
    'a-entity': any
    'a-camera': any
    'a-cursor': any
    'a-plane': any
    'a-box': any
    'a-text': any
  }
}

# file-kinds

Which kind of file a name says it is, for its icon and color on the web and the iPhone (#39885).

- `kinds.json`, `kinds`: each kind with its extensions (lower case, each in one kind) and the named color of its icon;
  `null` leaves the icon the color of its place.
- `other`: names that get the plain file icon. An unknown extension is never drawn as code, and `.key` is a Keynote deck or
  a private key.

Checked by `web/src/views/session/files/file-kinds.test.ts` and `apple/PersonaTests/FileGlyphTests.swift`. Each client
picks its own symbols and shades; a new extension goes into this list and both tables.

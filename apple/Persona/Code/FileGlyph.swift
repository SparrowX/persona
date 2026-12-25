import SwiftUI

/// What a file's name says it is, for its icon and color, wherever the app draws a file by its name (docs/apple/icons.md,
/// "One meaning, one symbol"). The kinds and their extensions are the web's too: `spec/fixtures/file-kinds` holds both
/// to one list.
nonisolated enum FileGlyph: CaseIterable {
    case pdf, document, slides, sheet, image, video, audio, archive, font, webPage, script, data, database, code, other

    /// A folder (a path ending in `/`) has no kind, whatever its name ends in.
    init(_ path: String) {
        self = path.hasSuffix("/") ? .other : Self.byExtension[(path as NSString).pathExtension.lowercased()] ?? .other
    }

    var symbol: String {
        switch self {
        case .pdf: Theme.Icon.pdf
        case .document: Theme.Icon.document
        case .slides: Theme.Icon.slides
        case .sheet: Theme.Icon.sheet
        case .image: Theme.Icon.photo
        case .video: Theme.Icon.video
        case .audio: Theme.Icon.voiceMessage
        case .archive: Theme.Icon.fileArchive
        case .font: Theme.Icon.fileFont
        case .webPage: Theme.Icon.servedPage
        case .script: Theme.Icon.terminal
        case .data, .code: Theme.Icon.code
        case .database: Theme.Icon.fileDatabase
        case .other: Theme.Icon.file
        }
    }

    /// Only for what people look for among other files; nil takes the color of the icon's place. A color says the kind,
    /// never a state: documents are indigo because blue is Needs you's.
    @MainActor var tint: Color? {
        switch self {
        case .pdf: Theme.Hue.red
        case .document: Theme.Hue.document
        case .slides: Theme.Hue.orange
        case .sheet: Theme.Hue.green
        case .image: Theme.Hue.teal
        case .video: Theme.Hue.purple
        case .audio: Theme.Hue.pink
        case .archive, .font, .webPage, .script, .data, .database, .code, .other: nil
        }
    }

    /// A plain file is never wrong: it is what an unknown extension gets, and `key`, a Keynote deck or a private key.
    static let byExtension: [String: FileGlyph] = {
        let table: [(FileGlyph, String)] = [
            (.pdf, "pdf"),
            (.document, "md markdown mdx mkd txt rst log rtf doc docx docm dot dotx odt pages wps wpd"),
            (.slides, "ppt pptx pptm pps ppsx potx odp"),
            (.sheet, "csv tsv tab xlsx xlsm xlsb xls ods numbers"),
            (.image, "png jpg jpeg gif webp heic heif avif svg bmp tif tiff ico"),
            (.video, "mp4 mov m4v webm mkv avi ogv wmv mpg mpeg"),
            (.audio, "mp3 wav flac m4a m4b aac ogg oga opus caf aiff aif amr"),
            (.archive, "zip gz tgz tar bz2 tbz2 tbz xz txz zst tzst 7z rar jar whl dmg pkg msi iso deb rpm apk ipa"),
            (.font, "woff woff2 ttf otf"),
            (.webPage, "html htm xhtml"),
            (.script, "sh bash zsh fish ksh"),
            (.data, "json jsonl jsonc json5 ndjson geojson webmanifest yml yaml toml plist xml ini cfg conf properties env lock"),
            (.database, "sql sqlite sqlite3 db"),
            (.code, """
            swift go js mjs cjs jsx ts tsx mts cts rs c h cc cpp cxx hpp hh hxx m mm java kt kts scala sc groovy gradle cs dart php css scss \
            less sass proto py pyi rb dockerfile mk cmake tf tfvars hcl r pl pm ex exs lua hs graphql gql vue svelte storyboard xib xcscheme \
            diff patch ipynb astro zig nim clj erl fs vb jl asm bat cmd ps1 mod sol nix csproj sln xcconfig pbxproj
            """),
        ]
        return Dictionary(uniqueKeysWithValues: table.flatMap { kind, exts in exts.split(separator: " ").map { (String($0), kind) } })
    }()
}

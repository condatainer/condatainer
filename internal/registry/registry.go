// Package registry talks to OCI registries: reference mapping, an authenticated
// client, and the operations built on them. Resolving a tag to a digest is the
// first; push and pull are the same transport.
//
// A registry is the server; OCI is the protocol it speaks. Everything here opens a
// connection or speaks the wire format, and nothing above it needs to know which.
//
// The cargo is a completed immutable artifact — a SquashFS `.sqf`, whether it is
// an overlay or a container root — published as generic OCI blobs through
// oras-go, so CondaTainer stays a static binary with no `oras` CLI on a compute
// node. A writable `.img` has no identity and is never distributed.
package registry

// Artifact and blob media types. The artifact type is manifest-level; the blob
// type is per-layer. Both are checked on pull, because an artifact of another
// kind served where an overlay is expected must fail at the transport rather
// than at mount.
const (
	ArtifactTypeOverlay  = "application/vnd.condatainer.overlay.v1"
	MediaTypeOverlayBlob = "application/vnd.condatainer.overlay.squashfs.v1"
)

// Standard OCI annotation keys. Registries and generic tooling read these, so a
// fact with a predefined slot goes in the slot rather than into a private key.
const (
	// AnnTitle carries the canonical artifact name, e.g. "grch38/genome/gencode".
	// It is the name a pull confirms it received, not a human blurb.
	AnnTitle = "org.opencontainers.image.title"
	// AnnVersion is the name's last segment.
	AnnVersion = "org.opencontainers.image.version"
	// AnnCreated is manifest.build.created in RFC 3339. Omitted rather than
	// filled with the push time.
	AnnCreated = "org.opencontainers.image.created"
	// AnnSource is the repository a package came from: the recipe collection the
	// artifact recorded, or PublishRequest.Source when the publisher supplies one.
	// GHCR links a package to a repository with this, so it is functional rather
	// than decorative. Omitted when neither is known.
	AnnSource = "org.opencontainers.image.source"
	// AnnDescription carries #DESC:. GHCR renders description but not title.
	AnnDescription = "org.opencontainers.image.description"
	// AnnURL carries #URL: — the upstream project or vendor page.
	AnnURL = "org.opencontainers.image.url"
	// AnnLicenses carries #LICENSE: as an SPDX expression, verbatim. Nothing
	// reads it back: whether a payload may be republished is decided before a
	// push by the artifact's own #REDISTRIBUTE:, never derived from a licence
	// string. This is documentation for whoever pulls it.
	AnnLicenses = "org.opencontainers.image.licenses"
)

// CondaTainer annotation keys, for facts the image spec has no slot for.
//
// Each one exists because a consumer must act on it *before* fetching the blob.
// Everything else an artifact knows travels inside it, where it is authoritative;
// mirroring the manifest into annotations would be a second copy free to drift.
//
// The org.condatainer.* prefix is fixed forever — changing it fragments metadata
// across old and new artifacts.
const (
	// AnnIdentityScheme and AnnIdentitySHA confirm a fetch is the artifact a lock
	// pinned, before spending the bytes.
	AnnIdentityScheme = "org.condatainer.identity.scheme"
	AnnIdentitySHA    = "org.condatainer.identity.sha256"
	// AnnEquivScheme and AnnEquivSHA gate the prebuilt candidate a name maps to,
	// without downloading it.
	AnnEquivScheme = "org.condatainer.equiv.scheme"
	AnnEquivSHA    = "org.condatainer.equiv.sha256"
	// AnnArch is the architecture the artifact runs on: amd64, arm64 or noarch.
	// A pull compares it with the host before any transfer, and it outranks the tag.
	AnnArch = "org.condatainer.arch"
	// AnnSchema is the embedded metadata schema, so a future format is refused
	// before the payload is transferred.
	AnnSchema = "org.condatainer.schema"
	// AnnCompression is the SquashFS compressor. The running kernel must support
	// it to mount the overlay, which is worth learning before the download.
	AnnCompression = "org.condatainer.squashfs.compression"
)

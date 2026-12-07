# registry/coord

Checks what names an OCI endpoint and what a published artifact points back to: a repository coordinate, a source URL and an audience.

- A rule `catalog` and `registry` share lives here, since `registry` imports `catalog`.
- The audience values are spelled here once. `registry.Audience` and a source's descriptor both check this list.

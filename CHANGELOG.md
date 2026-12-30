# Changelog

## [2.2.1](https://github.com/container-registry/helm-charts-oci-proxy/compare/v2.2.0...v2.2.1) (2026-12-30)


### Bug Fixes

* reject a negative n and end tag paging after the last tag ([#162](https://github.com/container-registry/helm-charts-oci-proxy/issues/162)) ([fc24a9f](https://github.com/container-registry/helm-charts-oci-proxy/commit/fc24a9fb942458f4b5556a15e2f4714c57c744a0))


### Documentation

* lead the README with air-gapped clusters and move details to docs ([#164](https://github.com/container-registry/helm-charts-oci-proxy/issues/164)) ([ee2587c](https://github.com/container-registry/helm-charts-oci-proxy/commit/ee2587cbea27a22ca9e4bb031599a95db7ce5398))
* short image proxying guide, details moved to a reference ([#151](https://github.com/container-registry/helm-charts-oci-proxy/issues/151)) ([adbafed](https://github.com/container-registry/helm-charts-oci-proxy/commit/adbafed8c50560776a5c0a0129bb2709660499d4))

## [2.2.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v2.1.1...v2.2.0) (2026-12-28)


### Features

* publish armv7 builds and switch to a distroless base image ([#147](https://github.com/container-registry/helm-charts-oci-proxy/issues/147)) ([cb64a94](https://github.com/container-registry/helm-charts-oci-proxy/commit/cb64a94d0f7f8402513be383f0da24527a882293))

## [2.1.1](https://github.com/container-registry/helm-charts-oci-proxy/compare/v2.1.0...v2.1.1) (2026-12-28)


### Bug Fixes

* build with Go 1.27.5 ([#152](https://github.com/container-registry/helm-charts-oci-proxy/issues/152)) ([2adb999](https://github.com/container-registry/helm-charts-oci-proxy/commit/2adb9996d4080b571a33f9e76d19488e12f853a9))
* count image annotation work in int64 and by size ([#154](https://github.com/container-registry/helm-charts-oci-proxy/issues/154)) ([317b15d](https://github.com/container-registry/helm-charts-oci-proxy/commit/317b15d71bd7e3bd6e0c21065bb1a946d66bdb53))

## [2.1.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v2.0.1...v2.1.0) (2026-12-28)


### Features

* map image repository prefixes and refine pre-warming ([#149](https://github.com/container-registry/helm-charts-oci-proxy/issues/149)) ([7f51c8b](https://github.com/container-registry/helm-charts-oci-proxy/commit/7f51c8b2a8a1e1408629e585af1bdaab0acc18d2))
* rewrite chart image references to registry mirrors ([#137](https://github.com/container-registry/helm-charts-oci-proxy/issues/137)) ([b2c9bc4](https://github.com/container-registry/helm-charts-oci-proxy/commit/b2c9bc4eb36905df35db1ac5f9a96a2f01afcc66))


### Bug Fixes

* **deps:** bump github.com/klauspost/compress from 1.19.2 to 1.20.2 ([#142](https://github.com/container-registry/helm-charts-oci-proxy/issues/142)) ([1309994](https://github.com/container-registry/helm-charts-oci-proxy/commit/1309994ff2c48aaa56a9a6e16b279a1cc62d8e67))
* **deps:** bump golang.org/x/sync from 0.24.0 to 0.25.0 in the go-dependencies group across 1 directory ([#131](https://github.com/container-registry/helm-charts-oci-proxy/issues/131)) ([4fe6f24](https://github.com/container-registry/helm-charts-oci-proxy/commit/4fe6f241adb8661114ba30f03e27af22cde49df0))
* **deps:** bump helm.sh/helm/v3 from 3.22.1 to 3.22.2 in the go-dependencies group ([#143](https://github.com/container-registry/helm-charts-oci-proxy/issues/143)) ([470bed8](https://github.com/container-registry/helm-charts-oci-proxy/commit/470bed836d65ba1950599248819152a6818dbc38))

## [2.0.1](https://github.com/container-registry/helm-charts-oci-proxy/compare/v2.0.0...v2.0.1) (2026-11-02)


### Bug Fixes

* **manifest:** resolve a tag to the index version it names exactly ([#117](https://github.com/container-registry/helm-charts-oci-proxy/issues/117)) ([76bc511](https://github.com/container-registry/helm-charts-oci-proxy/commit/76bc511daae95e20ea3618a99f2c0de8eed4f820))


### Code Refactoring

* keep one record per chart version and drop the blob store ([#119](https://github.com/container-registry/helm-charts-oci-proxy/issues/119)) ([70bfe20](https://github.com/container-registry/helm-charts-oci-proxy/commit/70bfe20a0c2312a1a228c556d94e8c702a7d25d4))

## [2.0.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.2.2...v2.0.0) (2026-11-02)


### ⚠ BREAKING CHANGES

* process-wide dependency rewriting, graceful shutdown, strict configuration ([#110](https://github.com/container-registry/helm-charts-oci-proxy/issues/110))

### Bug Fixes

* process-wide dependency rewriting, graceful shutdown, strict configuration ([#110](https://github.com/container-registry/helm-charts-oci-proxy/issues/110)) ([a3ef21c](https://github.com/container-registry/helm-charts-oci-proxy/commit/a3ef21cb44b3e48664a55221d1eb4960726d0e58))

## [1.2.2](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.2.1...v1.2.2) (2026-11-01)


### Performance Improvements

* **manifest:** stream chart conversion and prepare versions in parallel ([#107](https://github.com/container-registry/helm-charts-oci-proxy/issues/107)) ([501ec72](https://github.com/container-registry/helm-charts-oci-proxy/commit/501ec7248e095645017b9375bf3020ffe8358cea))

## [1.2.1](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.2.0...v1.2.1) (2026-11-01)


### Performance Improvements

* **manifest:** size the index cache for what it holds ([#103](https://github.com/container-registry/helm-charts-oci-proxy/issues/103)) ([3c1e812](https://github.com/container-registry/helm-charts-oci-proxy/commit/3c1e81231bab30ef28c62109e9eb43577558dc2b))

## [1.2.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.1.1...v1.2.0) (2026-11-01)


### Features

* **diag:** add DIAG_ADDR diagnostics listener and load replay rig ([#98](https://github.com/container-registry/helm-charts-oci-proxy/issues/98)) ([1ba02b3](https://github.com/container-registry/helm-charts-oci-proxy/commit/1ba02b34fadd60280e51d007a0d02908b193262c))


### Bug Fixes

* **deps:** bump the go-dependencies group across 1 directory with 2 updates ([#97](https://github.com/container-registry/helm-charts-oci-proxy/issues/97)) ([684e38e](https://github.com/container-registry/helm-charts-oci-proxy/commit/684e38ee850f95a424a9f04145c72fe079683ed2))
* **manifest:** answer 404 for chart versions published only as OCI artifacts ([#100](https://github.com/container-registry/helm-charts-oci-proxy/issues/100)) ([e4a9516](https://github.com/container-registry/helm-charts-oci-proxy/commit/e4a9516b92e442a47ce0364acbfe90a807493021))
* **manifest:** never package an upstream error page as a chart ([#99](https://github.com/container-registry/helm-charts-oci-proxy/issues/99)) ([de06931](https://github.com/container-registry/helm-charts-oci-proxy/commit/de06931af4953b5d0f1c0e0620c0cfaa9815a789))


### Documentation

* **deploy:** render the deployment diagram with SVGBob via Kroki ([#90](https://github.com/container-registry/helm-charts-oci-proxy/issues/90)) ([27da143](https://github.com/container-registry/helm-charts-oci-proxy/commit/27da1434f071886cf155062b0ff88a9049bbb641))

## [1.1.1](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.1.0...v1.1.1) (2026-09-25)


### Bug Fixes

* serve chart versions with build metadata by their OCI tag ([#85](https://github.com/container-registry/helm-charts-oci-proxy/issues/85)) ([e650a9f](https://github.com/container-registry/helm-charts-oci-proxy/commit/e650a9fefaa9674845ea2a9bbf78f3e2c3d96166))


### Documentation

* **readme:** standalone run, image tags, Harbor endpoint rules ([#82](https://github.com/container-registry/helm-charts-oci-proxy/issues/82)) ([ea2f065](https://github.com/container-registry/helm-charts-oci-proxy/commit/ea2f065f8d61f987774009f37b24e7ded42a87fc))

## [1.1.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v1.0.0...v1.1.0) (2026-09-22)


### Features

* **deploy:** OCI-based Flux deployment for prod ([#75](https://github.com/container-registry/helm-charts-oci-proxy/issues/75)) ([c0ac797](https://github.com/container-registry/helm-charts-oci-proxy/commit/c0ac797ea2b2d7a07b562c791751f9c2be6e9c58))


### Bug Fixes

* address open security alerts (oras-go CVEs, SSRF hardening) ([#55](https://github.com/container-registry/helm-charts-oci-proxy/issues/55)) ([6708f4b](https://github.com/container-registry/helm-charts-oci-proxy/commit/6708f4b55243dfc798895c78ae818844a46b66a1))
* **deps:** bump google.golang.org/grpc from 1.83.0 to 1.83.2 ([#70](https://github.com/container-registry/helm-charts-oci-proxy/issues/70)) ([99c3905](https://github.com/container-registry/helm-charts-oci-proxy/commit/99c3905948938962fce3c4313c510190d9496832))
* **deps:** bump the go-dependencies group across 1 directory with 3 updates ([#64](https://github.com/container-registry/helm-charts-oci-proxy/issues/64)) ([22fe848](https://github.com/container-registry/helm-charts-oci-proxy/commit/22fe84852b6384ec5980bae205fc569aa2d5e981))
* **manifest:** list tags from index for prerelease-only charts ([#73](https://github.com/container-registry/helm-charts-oci-proxy/issues/73)) ([8217cd0](https://github.com/container-registry/helm-charts-oci-proxy/commit/8217cd0aa13559a64870eef9affbb642decd7fe8))

## [1.0.0](https://github.com/container-registry/helm-charts-oci-proxy/compare/v0.1.8...v1.0.0) (2026-08-06)


### Features

* release workflow (release-please, keyless Harbor push, Artifact Hub) ([#53](https://github.com/container-registry/helm-charts-oci-proxy/issues/53)) ([2f8570c](https://github.com/container-registry/helm-charts-oci-proxy/commit/2f8570ccff4d16b7ce2c8f15f6989242782e500b))

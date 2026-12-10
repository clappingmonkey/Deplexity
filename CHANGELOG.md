# Changelog

## [0.6.0](https://github.com/clappingmonkey/Deplexity/compare/v0.5.1...v0.6.0) (2026-12-10)


### Features

* add --dry-run to export ([#156](https://github.com/clappingmonkey/Deplexity/issues/156)) ([aba68c7](https://github.com/clappingmonkey/Deplexity/commit/aba68c7994807ef9db42f74c294597a0d284fcb8))
* export project files and generated artifacts ([#155](https://github.com/clappingmonkey/Deplexity/issues/155)) ([b0c9b18](https://github.com/clappingmonkey/Deplexity/commit/b0c9b183b59cf2905e42c2f4015119fc9eb6f7f6)), closes [#133](https://github.com/clappingmonkey/Deplexity/issues/133)


### Bug Fixes

* **auth:** replace rod login with supervised chromedp helper and fix signal handling ([#136](https://github.com/clappingmonkey/Deplexity/issues/136)) ([a7672cf](https://github.com/clappingmonkey/Deplexity/commit/a7672cf42809ded5a84b2142e0e3e562157b9233))
* **auth:** store sessions privately and check them like export does ([#141](https://github.com/clappingmonkey/Deplexity/issues/141)) ([b27e762](https://github.com/clappingmonkey/Deplexity/commit/b27e7622d1e3a32fbedecb4db498c7c2f1711929))
* **client:** fail downloads that were cut off ([#158](https://github.com/clappingmonkey/Deplexity/issues/158)) ([59f8408](https://github.com/clappingmonkey/Deplexity/commit/59f84088aa706735e265713a71e87d5286804e0b))
* **client:** reuse connections, harden redirects and retries ([#131](https://github.com/clappingmonkey/Deplexity/issues/131)) ([53023e8](https://github.com/clappingmonkey/Deplexity/commit/53023e8ce12ad558424547d3025ff9f6da82423e))
* **cli:** keep -v output readable and report Ctrl+C plainly ([#154](https://github.com/clappingmonkey/Deplexity/issues/154)) ([a357592](https://github.com/clappingmonkey/Deplexity/commit/a3575927d119b548be4041f072ed8977b14e8eda))
* **deps:** update module github.com/chromedp/cdproto to v0.160.11 ([#138](https://github.com/clappingmonkey/Deplexity/issues/138)) ([c80ffa1](https://github.com/clappingmonkey/Deplexity/commit/c80ffa17d0726e5467ce9bdeec88eae0e2936b5a))
* **deps:** update module github.com/chromedp/cdproto to v0.160.12 ([#143](https://github.com/clappingmonkey/Deplexity/issues/143)) ([5e5b2e3](https://github.com/clappingmonkey/Deplexity/commit/5e5b2e34a3ddb01bd424c5a99eed45d3ea4df356))
* **deps:** update module github.com/chromedp/cdproto to v0.160.13 ([#147](https://github.com/clappingmonkey/Deplexity/issues/147)) ([5191c61](https://github.com/clappingmonkey/Deplexity/commit/5191c613dec885c3a2d1e86db10803c8ca10027e))
* **deps:** update module github.com/chromedp/chromedp to v0.24.1 ([#144](https://github.com/clappingmonkey/Deplexity/issues/144)) ([8496899](https://github.com/clappingmonkey/Deplexity/commit/84968995b04b1fbc3b68cc6b4068c07f8b820202))
* **deps:** update module github.com/chromedp/chromedp to v0.24.2 ([#148](https://github.com/clappingmonkey/Deplexity/issues/148)) ([92900a0](https://github.com/clappingmonkey/Deplexity/commit/92900a0ca5159135e9a8271ddfc1fd5ff60c725a))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.18 ([#129](https://github.com/clappingmonkey/Deplexity/issues/129)) ([8f7177f](https://github.com/clappingmonkey/Deplexity/commit/8f7177f700764478a45b678669eab413f94ab729))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.19 ([#135](https://github.com/clappingmonkey/Deplexity/issues/135)) ([624f5f0](https://github.com/clappingmonkey/Deplexity/commit/624f5f09599d35cb500e08d2ca6e88280d7e433f))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.20 ([#139](https://github.com/clappingmonkey/Deplexity/issues/139)) ([3a0f344](https://github.com/clappingmonkey/Deplexity/commit/3a0f344b5613b17b1010fb1e7095eb76074c8342))
* **deps:** update module golang.org/x/net to v0.63.0 ([#125](https://github.com/clappingmonkey/Deplexity/issues/125)) ([f2bd88b](https://github.com/clappingmonkey/Deplexity/commit/f2bd88b2878ea679beb7996454be18501864f98f))
* **export:** follow the umask for exported files and prune stale space copies ([#151](https://github.com/clappingmonkey/Deplexity/issues/151)) ([4c39a2c](https://github.com/clappingmonkey/Deplexity/commit/4c39a2c48efb1471426d87f7e6f34cf45f0e8b15))
* **export:** make refresh, resume and partial failures report correctly ([#137](https://github.com/clappingmonkey/Deplexity/issues/137)) ([c1ba07c](https://github.com/clappingmonkey/Deplexity/commit/c1ba07cd8eb5dae15437ad52d229aab716cb2c0d))
* keep API redirects on perplexity.ai ([#157](https://github.com/clappingmonkey/Deplexity/issues/157)) ([8cd670d](https://github.com/clappingmonkey/Deplexity/commit/8cd670d61e5e8eb9d0434ef69345373173e72717))

## [0.5.1](https://github.com/clappingmonkey/Deplexity/compare/v0.5.0...v0.5.1) (2026-11-16)


### Bug Fixes

* **deps:** update module github.com/alecthomas/kong to v1.17.0 ([#115](https://github.com/clappingmonkey/Deplexity/issues/115)) ([eb1d6f8](https://github.com/clappingmonkey/Deplexity/commit/eb1d6f8251be3d4f35636ea6f4c1f02612ab9cb8))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.14 ([#120](https://github.com/clappingmonkey/Deplexity/issues/120)) ([b813e64](https://github.com/clappingmonkey/Deplexity/commit/b813e64670174ea10f9222aeb1d40c37b14ffac8))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.15 ([#122](https://github.com/clappingmonkey/Deplexity/issues/122)) ([343f47c](https://github.com/clappingmonkey/Deplexity/commit/343f47cbef6cfbf11a3332079584e07d55348619))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.17 ([#123](https://github.com/clappingmonkey/Deplexity/issues/123)) ([c547119](https://github.com/clappingmonkey/Deplexity/commit/c5471199ef475d3deff6f09ec80cb8ac4baa497f))
* **deps:** update module golang.org/x/net to v0.62.0 ([#111](https://github.com/clappingmonkey/Deplexity/issues/111)) ([3d5fd4d](https://github.com/clappingmonkey/Deplexity/commit/3d5fd4d4770d5fd1aa9620573b2b74e35100b641))

## [0.5.0](https://github.com/clappingmonkey/Deplexity/compare/v0.4.3...v0.5.0) (2026-10-22)


### Features

* skip re-rendering unchanged PDFs ([#108](https://github.com/clappingmonkey/Deplexity/issues/108)) ([8eb5432](https://github.com/clappingmonkey/Deplexity/commit/8eb5432a00ad53ca9a6fb57f5b8a7de8056ab4b3))


### Bug Fixes

* **deps:** update module golang.org/x/net to v0.60.0 ([#100](https://github.com/clappingmonkey/Deplexity/issues/100)) ([cdd4ec8](https://github.com/clappingmonkey/Deplexity/commit/cdd4ec8a57fdb994708ffe3690d56fa852600309))
* **deps:** update module golang.org/x/net to v0.61.0 ([#102](https://github.com/clappingmonkey/Deplexity/issues/102)) ([61bf6a0](https://github.com/clappingmonkey/Deplexity/commit/61bf6a01231877a1a7370df1cc626dcd2f78170b))

## [0.4.3](https://github.com/clappingmonkey/Deplexity/compare/v0.4.2...v0.4.3) (2026-09-21)


### Bug Fixes

* require session user identity ([#86](https://github.com/clappingmonkey/Deplexity/issues/86)) ([880c61c](https://github.com/clappingmonkey/Deplexity/commit/880c61cacbd76bacbda13ea5a99fa744a6fd3488))

## [0.4.2](https://github.com/clappingmonkey/Deplexity/compare/v0.4.1...v0.4.2) (2026-09-14)


### Bug Fixes

* remove stale source sidecars ([#84](https://github.com/clappingmonkey/Deplexity/issues/84)) ([650c488](https://github.com/clappingmonkey/Deplexity/commit/650c48807a0155540375c6f7614c42cc71618285))
* report exported bookmark count ([#81](https://github.com/clappingmonkey/Deplexity/issues/81)) ([f9fc33d](https://github.com/clappingmonkey/Deplexity/commit/f9fc33dde429a0539a428991f41236df299c9eef))

## [0.4.1](https://github.com/clappingmonkey/Deplexity/compare/v0.4.0...v0.4.1) (2026-09-10)


### Bug Fixes

* avoid final retry backoff ([#79](https://github.com/clappingmonkey/Deplexity/issues/79)) ([031662c](https://github.com/clappingmonkey/Deplexity/commit/031662ce44ea17cd9da79f7d99dbb3f3915d1ffe))
* **deps:** update module golang.org/x/net to v0.59.0 ([#77](https://github.com/clappingmonkey/Deplexity/issues/77)) ([bafa836](https://github.com/clappingmonkey/Deplexity/commit/bafa836ecb57b22eb082f347ad7b7f793730027c))
* make PDF rendering interruptible ([#80](https://github.com/clappingmonkey/Deplexity/issues/80)) ([9710080](https://github.com/clappingmonkey/Deplexity/commit/9710080c21a5d4aee2d61c93d848ffecd9a9f472))

## [0.4.0](https://github.com/clappingmonkey/Deplexity/compare/v0.3.0...v0.4.0) (2026-09-08)


### Features

* export account-wide global skills once at top level ([#66](https://github.com/clappingmonkey/Deplexity/issues/66)) ([65256f8](https://github.com/clappingmonkey/Deplexity/commit/65256f898180c4758df897b8af733ee16a8b5caf))


### Bug Fixes

* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.12 ([#68](https://github.com/clappingmonkey/Deplexity/issues/68)) ([6f5e172](https://github.com/clappingmonkey/Deplexity/commit/6f5e172ea098a7c1a841829cbe21b92da1e18e1e))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.13 ([#70](https://github.com/clappingmonkey/Deplexity/issues/70)) ([3f530d0](https://github.com/clappingmonkey/Deplexity/commit/3f530d06ee554f273f92c26a9852cbe97ec7cee0))
* disambiguate space export paths ([#74](https://github.com/clappingmonkey/Deplexity/issues/74)) ([b436a58](https://github.com/clappingmonkey/Deplexity/commit/b436a5876834cd73616b31052c4f7fbf74937b48))
* make request pacing cancellable ([#76](https://github.com/clappingmonkey/Deplexity/issues/76)) ([c9c5bad](https://github.com/clappingmonkey/Deplexity/commit/c9c5badf0967b184112f2999e480507a8c6908fb))
* preserve thread slugs ([#75](https://github.com/clappingmonkey/Deplexity/issues/75)) ([1628e22](https://github.com/clappingmonkey/Deplexity/commit/1628e22571b0eed2e8d5d2ceec33d447f1dded0f))
* relist incomplete thread indexes ([#73](https://github.com/clappingmonkey/Deplexity/issues/73)) ([a234805](https://github.com/clappingmonkey/Deplexity/commit/a2348057d6856f8c6e0f4ea708d43e0b4e19425b))
* report incomplete thread exports ([#72](https://github.com/clappingmonkey/Deplexity/issues/72)) ([6117b42](https://github.com/clappingmonkey/Deplexity/commit/6117b42d5d1c53a6a95b7a15f2b64b02fae97e7f))

## [0.3.0](https://github.com/clappingmonkey/Deplexity/compare/v0.2.6...v0.3.0) (2026-08-29)


### Features

* export space instructions and attached skills ([#62](https://github.com/clappingmonkey/Deplexity/issues/62)) ([bbcc186](https://github.com/clappingmonkey/Deplexity/commit/bbcc186266e17bd5a7e6bbc0ee9d2a8aca27c50e))

## [0.2.6](https://github.com/clappingmonkey/Deplexity/compare/v0.2.5...v0.2.6) (2026-08-28)


### Bug Fixes

* **deps:** update module github.com/alecthomas/kong to v1.16.1 ([#55](https://github.com/clappingmonkey/Deplexity/issues/55)) ([8e02991](https://github.com/clappingmonkey/Deplexity/commit/8e02991bf01d184b99e8992eb2b1ed22e3d2b792))
* **deps:** update module golang.org/x/net to v0.58.0 ([#58](https://github.com/clappingmonkey/Deplexity/issues/58)) ([ab60bdc](https://github.com/clappingmonkey/Deplexity/commit/ab60bdc600a0361a0aee7f90b6e9ce2413d6bcac))
* resume incomplete thread exports ([#53](https://github.com/clappingmonkey/Deplexity/issues/53)) ([bd88f26](https://github.com/clappingmonkey/Deplexity/commit/bd88f269ded8437fef203a4b8204f3fdabd0fd43)), closes [#45](https://github.com/clappingmonkey/Deplexity/issues/45)

## [0.2.5](https://github.com/clappingmonkey/Deplexity/compare/v0.2.4...v0.2.5) (2026-07-15)


### Bug Fixes

* **deps:** update module github.com/alecthomas/kong to v1.16.0 ([#43](https://github.com/clappingmonkey/Deplexity/issues/43)) ([39727cc](https://github.com/clappingmonkey/Deplexity/commit/39727cceafc7d347f205cbc2806604e032e00cc1))

## [0.2.4](https://github.com/clappingmonkey/Deplexity/compare/v0.2.3...v0.2.4) (2026-07-14)


### Bug Fixes

* **deps:** update module golang.org/x/net to v0.57.0 ([#38](https://github.com/clappingmonkey/Deplexity/issues/38)) ([fe0347b](https://github.com/clappingmonkey/Deplexity/commit/fe0347b2d441a518ff13f499c7760abec66dcc4a))

## [0.2.3](https://github.com/clappingmonkey/Deplexity/compare/v0.2.2...v0.2.3) (2026-07-02)


### Bug Fixes

* **deps:** update module github.com/schollz/progressbar/v3 to v3.19.1 ([#34](https://github.com/clappingmonkey/Deplexity/issues/34)) ([89d5f46](https://github.com/clappingmonkey/Deplexity/commit/89d5f464445cafb3f1c146c4b21799c390c54db3))
* **deps:** update module golang.org/x/net to v0.56.0 ([#27](https://github.com/clappingmonkey/Deplexity/issues/27)) ([17d5f79](https://github.com/clappingmonkey/Deplexity/commit/17d5f79696e589fd258e8eb44d2860c0f76ed216))


### Documentation

* add terminal demo GIF to README ([#35](https://github.com/clappingmonkey/Deplexity/issues/35)) ([1730e66](https://github.com/clappingmonkey/Deplexity/commit/1730e66ddd358743b978a1b594fff539416c309f))
* remove "(coming soon)" from releases link ([#36](https://github.com/clappingmonkey/Deplexity/issues/36)) ([63468a0](https://github.com/clappingmonkey/Deplexity/commit/63468a03dc6ee97db3c27d91c9c09af2694bf9f1))

## [0.2.2](https://github.com/clappingmonkey/Deplexity/compare/v0.2.1...v0.2.2) (2026-05-30)


### Bug Fixes

* **ci:** add --repo flag to gh commands in auto-approve workflow ([217db79](https://github.com/clappingmonkey/Deplexity/commit/217db799d0c1f15492fd748d1d560c19c81a4c75))
* **ci:** add RENOVATE_REPOSITORIES to renovate workflow ([50f0792](https://github.com/clappingmonkey/Deplexity/commit/50f07920fd8c3e122fcb71c60c434a0255be76f7))
* **ci:** allow bazel lockfile updates and add repo labels ([f6cffcd](https://github.com/clappingmonkey/Deplexity/commit/f6cffcd6f8de0f3dc1efe62c9aa5c2c863b955bf))
* **ci:** use PAT for auto-approve instead of GitHub App token ([fad7414](https://github.com/clappingmonkey/Deplexity/commit/fad74149d6b8aebf2d499b063f18dc4e0807b328))
* **deps:** update module github.com/gpdf-dev/gpdf to v1.0.11 ([#4](https://github.com/clappingmonkey/Deplexity/issues/4)) ([5be7a0f](https://github.com/clappingmonkey/Deplexity/commit/5be7a0fc8445b61524424f6f404a1fd514e2fadc))
* **deps:** update module golang.org/x/net to v0.55.0 ([#8](https://github.com/clappingmonkey/Deplexity/issues/8)) ([93e9f2d](https://github.com/clappingmonkey/Deplexity/commit/93e9f2deda1b5ed8ce2df8cef9a34d515b90aae8))

## [0.2.1](https://github.com/clappingmonkey/Deplexity/compare/v0.2.0...v0.2.1) (2026-05-30)


### Bug Fixes

* **ci:** add platforms dep to MODULE.bazel for cross-compilation ([8a8068e](https://github.com/clappingmonkey/Deplexity/commit/8a8068e2fc82c6e2fbbeefac70925ea5a217c6e0))

## [0.2.0](https://github.com/clappingmonkey/Deplexity/compare/v0.1.0...v0.2.0) (2026-05-30)


### Features

* add adaptive rate limiting, network retries, and duplicate detection ([e368595](https://github.com/clappingmonkey/Deplexity/commit/e3685951ecf39cb4b60a2715a3dc64e506939c41))
* add Bazel 9 build system, CLI entrypoint, and unit tests ([dde7d97](https://github.com/clappingmonkey/Deplexity/commit/dde7d9740b0a3dbee38a62e9c52afa2a312c8a80))
* add chrome TLS fingerprint, verbose mode, and thread pagination ([3277c72](https://github.com/clappingmonkey/Deplexity/commit/3277c729c0adcb2e05781b52a181f634b7ade67b))
* add progress output, Ctrl+C support, and elapsed time ([ac93457](https://github.com/clappingmonkey/Deplexity/commit/ac93457be3c10f3c53d4e0d042b2f1aa5d5dcb95))
* copy thread files into space folders during export ([787c68e](https://github.com/clappingmonkey/Deplexity/commit/787c68e0106d9f689689d0aab33d462f9d37d7e5))
* switch to list_ask_threads API and add spaces endpoint ([0d8f521](https://github.com/clappingmonkey/Deplexity/commit/0d8f5216e03e3fa8e56fdb08fddedaee6829b581))
* two-phase resumable export with cached thread index ([d7da37b](https://github.com/clappingmonkey/Deplexity/commit/d7da37bcac8428a27a5176f27f05d01681c786b5))


### Bug Fixes

* add cmd/deplexity to repo (was excluded by gitignore) ([8543180](https://github.com/clappingmonkey/Deplexity/commit/85431801b36df1c8e00b3a28da9568a7acf4b423))
* add retry with backoff for 429/502/503/504 and fix pagination limit ([8ee833b](https://github.com/clappingmonkey/Deplexity/commit/8ee833be6b01e0300828963543216071f55cd837))
* eliminate cookie validation warnings by setting raw Cookie header ([16f802c](https://github.com/clappingmonkey/Deplexity/commit/16f802cfa89b65e3ed2396c2e392904756c42dce))
* populate space thread_uuids and omit zero created_at ([3062972](https://github.com/clappingmonkey/Deplexity/commit/306297255cb27779e257b43adc1f075ad3e68522))
* resolve PDF hang on long URLs and spurious exit message ([7c74141](https://github.com/clappingmonkey/Deplexity/commit/7c74141ab4c44474e2e602e38fa7dd18787832b2))
* use pointer for Space.CreatedAt to properly omit zero time ([bf50ca9](https://github.com/clappingmonkey/Deplexity/commit/bf50ca9eecf2f89074b8cf5fde4532bf6743ae6f))


### Documentation

* add README for public OSS release ([34180fb](https://github.com/clappingmonkey/Deplexity/commit/34180fb55d54c8b6c0ba121f87236863934f8817))
* clarify Ctrl+C behavior and signal handling pattern ([f90b121](https://github.com/clappingmonkey/Deplexity/commit/f90b121061d24713d725f12622109fc8b381e254))
* update LICENSE copyright holder name ([9ca3273](https://github.com/clappingmonkey/Deplexity/commit/9ca3273bacb8895c02dcba4e7d6330ccd102ae50))
* update README and AGENTS with PDF source format and signal handling changes ([07759b7](https://github.com/clappingmonkey/Deplexity/commit/07759b7298a29b41eb8f6313be3979b20ae8b4ed))
* update README and AGENTS.md with current architecture ([0507eec](https://github.com/clappingmonkey/Deplexity/commit/0507eecd0d9c2483a3d15fd1860d229fee26aae6))
* update README and AGENTS.md with space folder structure ([8f721f6](https://github.com/clappingmonkey/Deplexity/commit/8f721f66defd7339109ba48b387c097dd6c780f8))

# Changelog

## [0.20.2](https://github.com/johnbuluba/stonksnitch/compare/v0.20.1...v0.20.2) (2026-12-25)


### Bug Fixes

* **deps:** update module github.com/go-viper/mapstructure/v2 to v2.6.0 ([#28](https://github.com/johnbuluba/stonksnitch/issues/28)) ([8cae848](https://github.com/johnbuluba/stonksnitch/commit/8cae8482834557471d4912ccb02270d77791c603))

## [0.20.1](https://github.com/johnbuluba/stonksnitch/compare/v0.20.0...v0.20.1) (2026-12-21)


### Bug Fixes

* **config:** a pasted key that looks like a variable name is not repeated ([29731c7](https://github.com/johnbuluba/stonksnitch/commit/29731c7970c2ca88b262a9760f5266ad8643e7be))
* **ibkr:** corporate actions and transfers come out in a fixed order ([9584f27](https://github.com/johnbuluba/stonksnitch/commit/9584f27c659d1179fadcb7682a68010962a99e6e))
* **normalise:** a document is done only once all its days are written ([919c366](https://github.com/johnbuluba/stonksnitch/commit/919c36633f98125fa82e7508faf8a69030cc7163))
* **sinks:** a batch Wealthfolio refuses no longer stops the rest ([8c9b22e](https://github.com/johnbuluba/stonksnitch/commit/8c9b22ef7eaea3e206116d44c61a72ee65ba0ea5))
* **sinks:** a corporate action's cash reaches Wealthfolio apart from its shares ([be6bf54](https://github.com/johnbuluba/stonksnitch/commit/be6bf5402989a8e238223ded00f748abaccaf3ee))
* **sinks:** a short contract's fee leaves the cash on opening ([09e1276](https://github.com/johnbuluba/stonksnitch/commit/09e1276bd629ede86c40ef94d8d79540795635cf))
* **sinks:** trade prices replace Wealthfolio's own price of a free share ([67fb59e](https://github.com/johnbuluba/stonksnitch/commit/67fb59e29784406970ff437925435b48a25d25bf))
* **sinks:** Wealthfolio counts a contract in units of its margin ([aec8dd6](https://github.com/johnbuluba/stonksnitch/commit/aec8dd6f5659287e87e7d868b940081f69953972))
* **sinks:** Wealthfolio prices hand-priced shares from their trades too ([cef0ae1](https://github.com/johnbuluba/stonksnitch/commit/cef0ae1a29a569c3cdd18249da80a49f644d6eab))
* **sinks:** Wealthfolio tries the ticker when the ISIN finds the wrong listing ([7c67d5c](https://github.com/johnbuluba/stonksnitch/commit/7c67d5c00e64e411a04ba00505dcf5c73772cbc8))
* **sinks:** Wealthfolio's guard no longer refuses changed history ([923f1fc](https://github.com/johnbuluba/stonksnitch/commit/923f1fc0e7118a1db04bf2153d46a5ba881179e4))
* **sources:** answers missing what names their rows are not read silently ([7ffa27d](https://github.com/johnbuluba/stonksnitch/commit/7ffa27df5deee52257975de1d23330bac4b8d6d0))
* **store:** a share's daily price for the sinks counts all its lots ([944b301](https://github.com/johnbuluba/stonksnitch/commit/944b301b6a55a3459b01d80ad6a9bc444c86d766))

## [0.20.0](https://github.com/johnbuluba/stonksnitch/compare/v0.19.2...v0.20.0) (2026-12-21)


### Features

* **sinks:** show the sinks on the status page, in the API and in health ([5f4a950](https://github.com/johnbuluba/stonksnitch/commit/5f4a95058494646f6c9315705796583110df4c6d))
* **sinks:** Wealthfolio ([c530f62](https://github.com/johnbuluba/stonksnitch/commit/c530f62133a9146f78de2777c6fc3b205aa7c162))


### Bug Fixes

* **alerts:** say when the database is away, follow intervals, retry sinks soon ([b2554f6](https://github.com/johnbuluba/stonksnitch/commit/b2554f68515bd47e7fd3bd851b2a6b761a6f8331))
* **config:** config check runs the same checks as serve ([b0eeea1](https://github.com/johnbuluba/stonksnitch/commit/b0eeea178de11d5e11b7191e4d6b4fcec4b3f9dd))
* **config:** never echo a key pasted under secrets ([543f66a](https://github.com/johnbuluba/stonksnitch/commit/543f66a56a4fa8de91f99d2d746dc528ab504b7b))
* **engine:** syncs let go of their lock before the reading after them ([c970cf5](https://github.com/johnbuluba/stonksnitch/commit/c970cf5ba42c2b6f5cdc07395635ccaa97cc0bca))
* **etoro:** prices are in the listing's currency ([ba7fbd5](https://github.com/johnbuluba/stonksnitch/commit/ba7fbd5e02773c1c594861f35860fc04c7ae6a3c))
* **ibkr:** corporate actions and transfers name their instrument ([5ae81d9](https://github.com/johnbuluba/stonksnitch/commit/5ae81d9e0213c09c620772919e767441fb4c9faa))
* **normalise:** a rebuild writes every day an unchanged answer was received ([664b73e](https://github.com/johnbuluba/stonksnitch/commit/664b73e44bdc9afc8f858cd02eb73ad8d65d12fd))
* **returns:** say when deposits are known only up to the latest statement ([7aa9ace](https://github.com/johnbuluba/stonksnitch/commit/7aa9ace015be797861c7013e896cb25701f6c5b9))
* **server:** CSV cells starting with a tab or carriage return are guarded ([0de4b7a](https://github.com/johnbuluba/stonksnitch/commit/0de4b7a1745f37ec92001d8c6a796deda547f3e1))
* **server:** drop clients that never finish a request or sit idle ([75bd99f](https://github.com/johnbuluba/stonksnitch/commit/75bd99f012df92d1821e3da7ac3cc24d67e39cd8))
* **sinks:** Ghostfolio books tax given back as money back ([37f8c33](https://github.com/johnbuluba/stonksnitch/commit/37f8c3338954803d45d636394fc2596cb7768a79))
* **sinks:** Wealthfolio knows the Mexican and more German exchanges ([d610655](https://github.com/johnbuluba/stonksnitch/commit/d610655442c7199c718e9d3dee209a7eee3d209b))
* **sinks:** Wealthfolio moves an instrument off a listing that cannot be it ([47d96ec](https://github.com/johnbuluba/stonksnitch/commit/47d96ecb6e1b8889fb8b6ae74e6ff09ee3df316e))
* **sinks:** Wealthfolio prices contracts by the broker's daily value ([ca4a4d7](https://github.com/johnbuluba/stonksnitch/commit/ca4a4d7009b1cead47c6d119504f0781fc84b487))
* **sinks:** Wealthfolio takes only a listing on the instrument's market ([bbbdc60](https://github.com/johnbuluba/stonksnitch/commit/bbbdc6081db8fad1e5515e63867322064e04c00b))
* **store:** record a migration as applied only once it has run ([0858389](https://github.com/johnbuluba/stonksnitch/commit/085838937279f40ffe1ca33c93483ef8d374506e))
* **trading212:** keep the fees out of a trade's amount ([2b284fc](https://github.com/johnbuluba/stonksnitch/commit/2b284fc3d67c7bf45985cc94c64f35a2cb146d41))

## [0.19.2](https://github.com/johnbuluba/stonksnitch/compare/v0.19.1...v0.19.2) (2026-12-20)


### Bug Fixes

* **trading212:** a corporate action is in the instrument's currency ([c156eea](https://github.com/johnbuluba/stonksnitch/commit/c156eea0c6e0c89fb7030f2abb6a36128068291b))

## [0.19.1](https://github.com/johnbuluba/stonksnitch/compare/v0.19.0...v0.19.1) (2026-12-20)


### Bug Fixes

* **sinks:** Ghostfolio: send the shares a corporate action moves ([ad7050b](https://github.com/johnbuluba/stonksnitch/commit/ad7050bd832b5973833dfe9c50a7fb5272135044))

## [0.19.0](https://github.com/johnbuluba/stonksnitch/compare/v0.18.0...v0.19.0) (2026-12-20)


### Features

* **sinks:** Ghostfolio: add up the bookkeeping rows (setting combine) ([72bd0b1](https://github.com/johnbuluba/stonksnitch/commit/72bd0b199eb0b325288aeedcc07e42f044bf30b2))


### Bug Fixes

* **sinks:** Ghostfolio: a new account starts with the connection's cash ([9eda5e4](https://github.com/johnbuluba/stonksnitch/commit/9eda5e4452597a24a6e3e806322c93623850a76c))
* **sinks:** Ghostfolio: keep an instrument's listing when a lookup finds none ([bcd22d0](https://github.com/johnbuluba/stonksnitch/commit/bcd22d00aedd0ac8161b81af767e30d23a826ca7))
* **sinks:** Ghostfolio: name a manual instrument after its trades ([980a27e](https://github.com/johnbuluba/stonksnitch/commit/980a27ed96a491ac50d5ca3e045708f9d27ffa51))

## [0.18.0](https://github.com/johnbuluba/stonksnitch/compare/v0.17.0...v0.18.0) (2026-12-20)


### Features

* **sinks:** Ghostfolio sink that copies the history ([986009e](https://github.com/johnbuluba/stonksnitch/commit/986009e8941fe24b44214e4a9e3edb2e4884f205))
* **sinks:** Ghostfolio: every row is an activity of its own ([3a519ec](https://github.com/johnbuluba/stonksnitch/commit/3a519ec00e95ade8d47c867df872f8bc36ed5366))
* **sinks:** Ghostfolio: options as results, fees per day, fees in another currency on their own ([24dd5d4](https://github.com/johnbuluba/stonksnitch/commit/24dd5d4bf5eb04ac5d4f8b82c0b373d8f02897eb))


### Bug Fixes

* **sinks:** Ghostfolio: read only id and comment from the activity list ([e16760a](https://github.com/johnbuluba/stonksnitch/commit/e16760a8e28463f0c0d7fc1a985a6e2d48ba3c53))
* **sinks:** Ghostfolio: try a read again when Ghostfolio fails it ([6ff871f](https://github.com/johnbuluba/stonksnitch/commit/6ff871f7e7c78d8b59165279b2e12aeb16a3b24e))

## [0.17.0](https://github.com/johnbuluba/stonksnitch/compare/v0.16.0...v0.17.0) (2026-12-18)


### Features

* **etoro:** currency conversion fees are the fee of their deposit ([4f2bb2c](https://github.com/johnbuluba/stonksnitch/commit/4f2bb2cf728c8c189f6e08ee72edd8c9101b27aa))
* **etoro:** record withholding tax on statement dividends ([1d3be2c](https://github.com/johnbuluba/stonksnitch/commit/1d3be2c24c9b475ef4c14674988a0d4c02a4ca97))
* **ibkr:** opened_on set later reads the history before the oldest statement ([47e039b](https://github.com/johnbuluba/stonksnitch/commit/47e039b8762718ba2c4ccd0654c922463d315257))
* returns since the first deposit ([61fc488](https://github.com/johnbuluba/stonksnitch/commit/61fc488f3f9a41d22258616ce3fed5dad173e96f))
* sinks, starting with Actual Budget ([567eed7](https://github.com/johnbuluba/stonksnitch/commit/567eed75d7da92616d67992e5c1ea3bcfa4d681a))
* **trading212:** trades of instruments no longer held say what they are ([48a96d6](https://github.com/johnbuluba/stonksnitch/commit/48a96d643fe39ad9706044d71bb5b7c3b42ecc50))


### Bug Fixes

* **sink:** a run with nothing to send fails, and left-out connections are logged by name ([5578c48](https://github.com/johnbuluba/stonksnitch/commit/5578c48e9da7274b61360e241774fd3d9d687289))
* **store:** use bun.List for the returns type list ([715c7d6](https://github.com/johnbuluba/stonksnitch/commit/715c7d669415135eec84db93be45fe58e943ae09))

## [0.16.0](https://github.com/johnbuluba/stonksnitch/compare/v0.15.1...v0.16.0) (2026-12-18)


### Features

* **chart:** values schema, and no guessed Artifact Hub category ([cea2b13](https://github.com/johnbuluba/stonksnitch/commit/cea2b1300822329b230de526d67f7e40340f4d80))

## [0.15.1](https://github.com/johnbuluba/stonksnitch/compare/v0.15.0...v0.15.1) (2026-12-17)


### Bug Fixes

* **deps:** update module github.com/shopspring/decimal to v1.6.0 ([#14](https://github.com/johnbuluba/stonksnitch/issues/14)) ([634cd81](https://github.com/johnbuluba/stonksnitch/commit/634cd81fad71c1fae90d0172fd33774c5df7cac8))

## [0.15.0](https://github.com/johnbuluba/stonksnitch/compare/v0.14.1...v0.15.0) (2026-12-17)


### Features

* a look of its own ([723472b](https://github.com/johnbuluba/stonksnitch/commit/723472bc51db4d2caaa23d93f70fdc365e6f50a8))

## [0.14.1](https://github.com/johnbuluba/stonksnitch/compare/v0.14.0...v0.14.1) (2026-12-17)


### Bug Fixes

* Trading 212 after a first live account ([fa63aed](https://github.com/johnbuluba/stonksnitch/commit/fa63aed7e84c77c53932d15bc0365e514a5e7722))

## [0.14.0](https://github.com/johnbuluba/stonksnitch/compare/v0.13.0...v0.14.0) (2026-12-17)


### Features

* Trading 212 as a broker ([8c3ab88](https://github.com/johnbuluba/stonksnitch/commit/8c3ab88d3e2a77255525426866936995c7bbb7dd))

## [0.13.0](https://github.com/johnbuluba/stonksnitch/compare/v0.12.0...v0.13.0) (2026-12-17)


### Features

* **api:** transactions say when the limit cut the list short ([50f1f9e](https://github.com/johnbuluba/stonksnitch/commit/50f1f9e9d696b7556d0bafb38f645e36e5ff158f))


### Bug Fixes

* a connection removed from the configuration leaves every figure ([50f1f9e](https://github.com/johnbuluba/stonksnitch/commit/50f1f9e9d696b7556d0bafb38f645e36e5ff158f))
* a failed connection is tried again at once after its key or settings changed ([50f1f9e](https://github.com/johnbuluba/stonksnitch/commit/50f1f9e9d696b7556d0bafb38f645e36e5ff158f))

## [0.12.0](https://github.com/johnbuluba/stonksnitch/compare/v0.11.0...v0.12.0) (2026-12-17)


### Features

* describe the API in OpenAPI and generate the server from it ([8e90f26](https://github.com/johnbuluba/stonksnitch/commit/8e90f2662298d429ae8a59cf5ee7bdd09317fd8c))


### Bug Fixes

* correct the API description and check it in CI ([3042c71](https://github.com/johnbuluba/stonksnitch/commit/3042c714c5faff90bc91200741a66bedce906fce))

## [0.11.0](https://github.com/johnbuluba/stonksnitch/compare/v0.10.0...v0.11.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* the fields and CSV columns ending in _eur now end in _base (amount_base, total_base, ...), and the view column portfolio_daily.total_eur is total_base. Answers name the currency in X-Stonksnitch-Base-Currency.

### Features

* value everything in a configurable base currency ([e254abd](https://github.com/johnbuluba/stonksnitch/commit/e254abd390042a5a35d8eea811ee631f5476c552))

## [0.10.0](https://github.com/johnbuluba/stonksnitch/compare/v0.9.0...v0.10.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* the image has no default command any more. Run it with `serve` as the argument (the Helm chart already does); the binary is at /ko-app/stonksnitch.

### Build System

* build the image with ko instead of a Dockerfile ([791a87a](https://github.com/johnbuluba/stonksnitch/commit/791a87a5f0ff6ca710c1249fee6cd8042b33994e))

## [0.9.0](https://github.com/johnbuluba/stonksnitch/compare/v0.8.0...v0.9.0) (2026-12-17)


### Features

* signed releases with build provenance and an SBOM ([16544cb](https://github.com/johnbuluba/stonksnitch/commit/16544cb1afaaad3cdc00a9d9977153f513db607d))

## [0.8.0](https://github.com/johnbuluba/stonksnitch/compare/v0.7.0...v0.8.0) (2026-12-17)


### Features

* cash per currency, in its own currency, in the API and on the page ([8ad1bdf](https://github.com/johnbuluba/stonksnitch/commit/8ad1bdfc3e3d19c83b3afed25cc51f6205f3d688))

## [0.7.0](https://github.com/johnbuluba/stonksnitch/compare/v0.6.0...v0.7.0) (2026-12-17)


### Features

* import eToro account statements ([fe299bc](https://github.com/johnbuluba/stonksnitch/commit/fe299bc4088cb59f8e45ac921d32621117e59fb4))

## [0.6.0](https://github.com/johnbuluba/stonksnitch/compare/v0.5.0...v0.6.0) (2026-12-17)


### Features

* movers, how each holding moved over a day, a week or a month ([7a3490c](https://github.com/johnbuluba/stonksnitch/commit/7a3490c53532420463767cb1c38be06defd598e0))

## [0.5.0](https://github.com/johnbuluba/stonksnitch/compare/v0.4.1...v0.5.0) (2026-12-17)


### Features

* one instrument model across brokers ([200ba6d](https://github.com/johnbuluba/stonksnitch/commit/200ba6d9fb93129d87b24e79c95caaa17dd79925))


### Bug Fixes

* instrument matching after review ([55793b5](https://github.com/johnbuluba/stonksnitch/commit/55793b5d881273dfea2d4f3e1be9ef4bf8964496))

## [0.4.1](https://github.com/johnbuluba/stonksnitch/compare/v0.4.0...v0.4.1) (2026-12-17)


### Bug Fixes

* share bars on the page compare the rows with each other ([071044e](https://github.com/johnbuluba/stonksnitch/commit/071044e6dfa459c6fef0cc9103b12e26a2550cd7))

## [0.4.0](https://github.com/johnbuluba/stonksnitch/compare/v0.3.1...v0.4.0) (2026-12-17)


### Features

* holdings merged across brokers, allocation, and value changes ([8da981f](https://github.com/johnbuluba/stonksnitch/commit/8da981f3a037f3fc07eed15986e5acdf8e07865d))

## [0.3.1](https://github.com/johnbuluba/stonksnitch/compare/v0.3.0...v0.3.1) (2026-12-17)


### Bug Fixes

* the dashboard role is also allowed to connect to the database ([ed3ee5f](https://github.com/johnbuluba/stonksnitch/commit/ed3ee5fae9cf3c9907a50b11351a9f4f8bc833fc))

## [0.3.0](https://github.com/johnbuluba/stonksnitch/compare/v0.2.1...v0.3.0) (2026-12-17)


### Features

* a database view and read role for dashboards, and the last open review points ([c840df0](https://github.com/johnbuluba/stonksnitch/commit/c840df066e30843b3fa1d22e9cc092c8f46bfbe5))

## [0.2.1](https://github.com/johnbuluba/stonksnitch/compare/v0.2.0...v0.2.1) (2026-12-17)


### Bug Fixes

* tidy-up of the points left open by the two reviews ([fc76b0c](https://github.com/johnbuluba/stonksnitch/commit/fc76b0cca8a6cfc0079dc422cca6e7382627728b))

## [0.2.0](https://github.com/johnbuluba/stonksnitch/compare/v0.1.0...v0.2.0) (2026-12-17)


### Features

* normalise runner and the queries behind the read API ([a0818dd](https://github.com/johnbuluba/stonksnitch/commit/a0818ddef1a51bbbfd8865c7b29be8ada47ec568))
* read API with CSV, euro values from ECB rates, and the account overview on the status page ([c581ed3](https://github.com/johnbuluba/stonksnitch/commit/c581ed33f0d346fce3a6d20ec2facdf3edd5477d))
* read Freedom24's second date format, keep account numbers out of metrics, document stage 1 ([0ccf124](https://github.com/johnbuluba/stonksnitch/commit/0ccf124247cad71ccf4872eaac05cb6f1f62d7a1))
* record model and derived tables for positions, cash, totals and transactions ([94c0c31](https://github.com/johnbuluba/stonksnitch/commit/94c0c3181e801996695df0c35539c20d6a2fb94d))
* turn eToro answers into positions, contracts, copies, cash, totals and trades ([29af91a](https://github.com/johnbuluba/stonksnitch/commit/29af91aeb170f607fa815f22fd0fdcf2bc9c8239))
* turn IBKR and Freedom24 answers into positions, cash, totals and transactions ([7b59b37](https://github.com/johnbuluba/stonksnitch/commit/7b59b3701ba9b7546cc7c92e607592cb7a4b11c4))


### Bug Fixes

* findings of the stage 1 review ([d3753d6](https://github.com/johnbuluba/stonksnitch/commit/d3753d67cc4735a44a4f92a73dd97b3fdb823f6d))

## 0.1.0 (2026-12-17)


### Features

* Helm chart, and GitHub Actions that publish the image and the chart ([762a33d](https://github.com/johnbuluba/stonksnitch/commit/762a33d6d268a6e3002dffb9533ed3043881fdc0))


### Bug Fixes

* a connection is claimed as soon as a background sync is requested ([ae28e1f](https://github.com/johnbuluba/stonksnitch/commit/ae28e1ff52b107379fafecd0b60eb297526c164a))
* build with Go 1.26.12 for the net/http security fixes ([74b663e](https://github.com/johnbuluba/stonksnitch/commit/74b663e48a3a1f75530da73bd456e980a7e3bcb6))
* findings of the stage 0 code review ([fb9367f](https://github.com/johnbuluba/stonksnitch/commit/fb9367fe3bff3819547097268e2ad2f65d9e67a7))

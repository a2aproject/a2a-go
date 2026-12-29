# Changelog

## [2.10.0](https://github.com/a2aproject/a2a-go/compare/v2.9.0...v2.10.0) (2026-12-29)


### Features

* **a2aclient/oauth:** support client secrets and OIDC ID tokens ([#673](https://github.com/a2aproject/a2a-go/issues/673)) ([5642cba](https://github.com/a2aproject/a2a-go/commit/5642cba2c4562769ed88624487fef4cc03bce7de))
* add OpenTelemetry plugin with traces ([#616](https://github.com/a2aproject/a2a-go/issues/616)) ([cac6958](https://github.com/a2aproject/a2a-go/commit/cac6958547cde518f84c982da71baded5af9d6e2))
* keep stream open on input-required task state ([#625](https://github.com/a2aproject/a2a-go/issues/625)) ([51ce24f](https://github.com/a2aproject/a2a-go/commit/51ce24fbaeeaeb3905ea19e8066e2bcf606929d6))
* support application/a2a-agent-card+json media type for agent cards ([#626](https://github.com/a2aproject/a2a-go/issues/626)) ([c9d77bd](https://github.com/a2aproject/a2a-go/commit/c9d77bd6a3048922fcff8dab813e2058396ee036))


### Bug Fixes

* **a2aacp:** preserve queued execution interruptions ([#623](https://github.com/a2aproject/a2a-go/issues/623)) ([354bd99](https://github.com/a2aproject/a2a-go/commit/354bd991edf97e5538dc4256524dc588ab619bd2))
* **a2aclient/oauth:** fall back to agent card scheme on 401 Bearer challenge ([#672](https://github.com/a2aproject/a2a-go/issues/672)) ([2b2d7de](https://github.com/a2aproject/a2a-go/commit/2b2d7dea5a5cd98fe2aa96848b2b7b881bb61368))
* **a2aclient:** resolve request tenant before plugins and interceptors ([#632](https://github.com/a2aproject/a2a-go/issues/632)) ([bac1f50](https://github.com/a2aproject/a2a-go/commit/bac1f504561c7ba01ffa1983694a05bec85adbe5))
* **a2acrypto:** bind JWS algorithm to key type and curve ([#637](https://github.com/a2aproject/a2a-go/issues/637)) ([315b298](https://github.com/a2aproject/a2a-go/commit/315b29855dc6220376aaf4699dbdfc99fc5f29ad))
* **a2a:** omit nil initial message from submitted task history ([#651](https://github.com/a2aproject/a2a-go/issues/651)) ([cdf7f0d](https://github.com/a2aproject/a2a-go/commit/cdf7f0d23860c2b613f3e8ecd20e4a0fdae90d5e))
* **a2aotel:** report raw transport status code in client error.type ([#633](https://github.com/a2aproject/a2a-go/issues/633)) ([200e2f9](https://github.com/a2aproject/a2a-go/commit/200e2f90436bbc2d4032e6cf82fce11b3f412cc7))
* **a2asrv:** preserve Before context in After on interceptor short-circuit ([#638](https://github.com/a2aproject/a2a-go/issues/638)) ([9be1e13](https://github.com/a2aproject/a2a-go/commit/9be1e13ad855dee288a29227941c5e1f7281ae87))
* **a2asrv:** return activated extensions over HTTP ([#648](https://github.com/a2aproject/a2a-go/issues/648)) ([6b35fc4](https://github.com/a2aproject/a2a-go/commit/6b35fc454caaf8b92fa039eeb3a563671430f21d))
* **a2asrv:** wait for the agent on cluster follow-ups to interrupted tasks ([#671](https://github.com/a2aproject/a2a-go/issues/671)) ([1f82680](https://github.com/a2aproject/a2a-go/commit/1f826801fc882c45a65dc83cc4f0e1253dfb8206))
* **a2av0:** honor configured transport endpoints ([#602](https://github.com/a2aproject/a2a-go/issues/602)) ([f36f62a](https://github.com/a2aproject/a2a-go/commit/f36f62a3af6aa1dade4570aaa53e33988e34053f))
* **a2av0:** pass push config list and delete responses through legacy interceptors ([#606](https://github.com/a2aproject/a2a-go/issues/606)) ([6809cbd](https://github.com/a2aproject/a2a-go/commit/6809cbd254251e5b3e564fe920a7c8d336c9beaf))
* **a2av0:** send v0.3 results for push config list and delete over JSON-RPC ([#607](https://github.com/a2aproject/a2a-go/issues/607)) ([050b5f5](https://github.com/a2aproject/a2a-go/commit/050b5f55e4d621ea5915617935039d8ed9be7376))
* **jsonrpc:** classify invalid request envelopes ([#579](https://github.com/a2aproject/a2a-go/issues/579)) ([680aa3d](https://github.com/a2aproject/a2a-go/commit/680aa3d9499a2fcdb74eaa87351cfd94e0c8752f))
* **pbconv:** set the final flag on v0.3 gRPC status updates ([#624](https://github.com/a2aproject/a2a-go/issues/624)) ([2e1a206](https://github.com/a2aproject/a2a-go/commit/2e1a20692faf9ad7f947180f66e0ebfda56c3319))
* **taskstore:** paginate task IDs containing underscores ([#615](https://github.com/a2aproject/a2a-go/issues/615)) ([6d5931d](https://github.com/a2aproject/a2a-go/commit/6d5931d0869150267fbaa2d3640ed4e6e966772a))
* **workqueue:** settle items after execution cancellation ([#659](https://github.com/a2aproject/a2a-go/issues/659)) ([edc8906](https://github.com/a2aproject/a2a-go/commit/edc8906b090c034b937b6292a44caf1b22d17cb5))

## [2.9.0](https://github.com/a2aproject/a2a-go/compare/v2.8.0...v2.9.0) (2026-11-17)


### Features

* **plugins:** extend clients and servers with `a2aclient.WithPlugins` and `a2asrv.WithPlugins`. Client plugins wrap calls; server plugins wrap calls, the agent executor, the task store and push delivery. The `a2aplugin` package builds plugins from hooks ([#572](https://github.com/a2aproject/a2a-go/issues/572), [#581](https://github.com/a2aproject/a2a-go/issues/581)) ([5216340](https://github.com/a2aproject/a2a-go/commit/5216340842ab8a2034c46472b1b98b89778fdbe1), [b25d155](https://github.com/a2aproject/a2a-go/commit/b25d15533c547366944432be5484e17c73ead4c8))
* **a2aclient/oauth:** OAuth 2.0 client support. `oauth.Manager` discovers authorization servers from agent cards and Protected Resource Metadata, signs users in (authorization code or device grant), and its plugin attaches and refreshes tokens ([#568](https://github.com/a2aproject/a2a-go/issues/568), [#570](https://github.com/a2aproject/a2a-go/issues/570)) ([c42999a](https://github.com/a2aproject/a2a-go/commit/c42999aaa6ae523dcd4a5c821bc8fe69b9cebeee), [50dd177](https://github.com/a2aproject/a2a-go/commit/50dd177ce2dd18fb51f1e135406958e73be961da))
* **a2aclient:** errors received from a server carry the response HTTP headers or gRPC metadata in `a2a.Error.ServiceParams` ([#595](https://github.com/a2aproject/a2a-go/issues/595)) ([d6a1d26](https://github.com/a2aproject/a2a-go/commit/d6a1d2605b3c41593ef5fee56c570c319329dd0d))
* **a2asrv:** pass the client's accepted output modes to agents in `ExecutorContext.AcceptedOutputModes` ([#603](https://github.com/a2aproject/a2a-go/issues/603)) ([57ee56c](https://github.com/a2aproject/a2a-go/commit/57ee56c589a386d6792fa5d8a71ef9866cb7291b))


### Behavior Changes

* **a2asrv:** `SendMessage` and `SendStreamingMessage` return at most `Config.HistoryLength` messages of task history ([#603](https://github.com/a2aproject/a2a-go/issues/603)) ([57ee56c](https://github.com/a2aproject/a2a-go/commit/57ee56c589a386d6792fa5d8a71ef9866cb7291b))
* **a2asrv:** `NewAgentCardEnforcer` rejects messages with a push config when the card doesn't support push notifications ([#603](https://github.com/a2aproject/a2a-go/issues/603)) ([57ee56c](https://github.com/a2aproject/a2a-go/commit/57ee56c589a386d6792fa5d8a71ef9866cb7291b))
* **a2asrv:** a message reply gets the execution's contextId when the agent doesn't set one, and its taskId is cleared ([#577](https://github.com/a2aproject/a2a-go/issues/577), [#609](https://github.com/a2aproject/a2a-go/issues/609)) ([eee75ec](https://github.com/a2aproject/a2a-go/commit/eee75ec0a19c34b7acdc7b73a2b6a60cae6db8d3), [97de334](https://github.com/a2aproject/a2a-go/commit/97de3341e6375a0e9746aeeaeaac1687a61c441f))
* **a2asrv:** getting a missing push config returns `TaskNotFound` instead of an internal error, and a REST push config delete returns `{}` ([#578](https://github.com/a2aproject/a2a-go/issues/578), [#600](https://github.com/a2aproject/a2a-go/issues/600)) ([ff3fcf8](https://github.com/a2aproject/a2a-go/commit/ff3fcf8e0e8116ea632253a8c097604fd26566ae), [0d1ac2a](https://github.com/a2aproject/a2a-go/commit/0d1ac2ac3dc6d399beb46b17dedc7040da38b0ac))
* **a2aclient:** a JSON-RPC HTTP error without a JSON-RPC body is an `*a2a.Error` (`ErrUnauthenticated` for 401, `ErrUnauthorized` for 403, `ErrServerError` otherwise) instead of a plain error ([#595](https://github.com/a2aproject/a2a-go/issues/595)) ([d6a1d26](https://github.com/a2aproject/a2a-go/commit/d6a1d2605b3c41593ef5fee56c570c319329dd0d))
* **a2aclient:** stream responses of an unknown type are skipped instead of ending the stream with an error ([#532](https://github.com/a2aproject/a2a-go/issues/532)) ([212512b](https://github.com/a2aproject/a2a-go/commit/212512baed61debe155681fb0e6e34cb42d65313))


### Bug Fixes

* **a2a:** accept pointer OAuth flow types when marshalling ([#541](https://github.com/a2aproject/a2a-go/issues/541)) ([fe407e3](https://github.com/a2aproject/a2a-go/commit/fe407e34cbe75643647b8682e42b5a3fd424d978))
* **a2aacp:** don't count exited agents in makeRoom ([#563](https://github.com/a2aproject/a2a-go/issues/563)) ([6b0c5bd](https://github.com/a2aproject/a2a-go/commit/6b0c5bd4d85f4ba74ea594779d147a83a551c2b7))
* **a2aacp:** drop empty parts instead of sending a block without content ([#594](https://github.com/a2aproject/a2a-go/issues/594)) ([d8323ce](https://github.com/a2aproject/a2a-go/commit/d8323ce3849fd8eade300c30aa142dffccac1638))
* **a2aacp:** fail turns of a stopped agent with `AgentStoppedError` ([#573](https://github.com/a2aproject/a2a-go/issues/573)) ([4acb390](https://github.com/a2aproject/a2a-go/commit/4acb3905cc11c9d888c4137fa87e03bdbdf0f22e))
* **a2aacp:** release the context lock before reporting the end of a turn, so `RejectBusyContext` accepts the next message ([#601](https://github.com/a2aproject/a2a-go/issues/601)) ([964e814](https://github.com/a2aproject/a2a-go/commit/964e814b1020fd61f71ee6f68edaa16adacd8446))
* **a2aacp:** reserve pool capacity during startup ([#587](https://github.com/a2aproject/a2a-go/issues/587)) ([621d73b](https://github.com/a2aproject/a2a-go/commit/621d73b85a90703fc32cc94337c051a6358d8046))
* **a2av0:** keep unset ListTasks history length unset ([#527](https://github.com/a2aproject/a2a-go/issues/527)) ([9b4435f](https://github.com/a2aproject/a2a-go/commit/9b4435f73e642c19c9d3756a2c0214b4b92014b9))
* **pbconv:** leave an unset ListTasks page size unset ([#576](https://github.com/a2aproject/a2a-go/issues/576)) ([5a3d99d](https://github.com/a2aproject/a2a-go/commit/5a3d99df84ac36e9b83cde8fb3e2ada8c457b6b6))
* **sse:** support carriage-return event line endings ([#487](https://github.com/a2aproject/a2a-go/issues/487)) ([ecaea9c](https://github.com/a2aproject/a2a-go/commit/ecaea9c5cb8f66f198267169c7e6c57f79b0940f))
* **taskexec:** don't end remote subscriptions at the caller's message ([#575](https://github.com/a2aproject/a2a-go/issues/575)) ([d0710f5](https://github.com/a2aproject/a2a-go/commit/d0710f58993aae98b5d22e02dc1da1a0210028fc))

## [2.8.0](https://github.com/a2aproject/a2a-go/compare/v2.7.0...v2.8.0) (2026-11-06)


### Features

* **a2aacp:** add an A2A agent executor for Agent Client Protocol (ACP) agents ([#491](https://github.com/a2aproject/a2a-go/issues/491), [#492](https://github.com/a2aproject/a2a-go/issues/492), [#493](https://github.com/a2aproject/a2a-go/issues/493), [#494](https://github.com/a2aproject/a2a-go/issues/494), [#530](https://github.com/a2aproject/a2a-go/issues/530), [#545](https://github.com/a2aproject/a2a-go/issues/545), [#548](https://github.com/a2aproject/a2a-go/issues/548), [#552](https://github.com/a2aproject/a2a-go/issues/552), [#562](https://github.com/a2aproject/a2a-go/issues/562))
* **a2agrpc:** add GRPCConnectionPool for gRPC client connection reuse (fixes [#109](https://github.com/a2aproject/a2a-go/issues/109)) ([#382](https://github.com/a2aproject/a2a-go/issues/382)) ([a2411f7](https://github.com/a2aproject/a2a-go/commit/a2411f7a6fc2753f364e37b999f128ac5ddec29d))
* **a2asrv:** add NewErrorSanitizer, an opt-in interceptor which logs request errors in full and sends clients only A2A errors ([#552](https://github.com/a2aproject/a2a-go/issues/552)) ([ece71bc](https://github.com/a2aproject/a2a-go/commit/ece71bc039803d91637b45475d11b47c67ceb782))
* **a2asrv:** agent card HTTP caching (ETag/304, opt-in Cache-Control) ([#496](https://github.com/a2aproject/a2a-go/issues/496)) ([313efd9](https://github.com/a2aproject/a2a-go/commit/313efd9939e69821fc0f550145eb29e3d3cc24c2))
* implement structured input extension ([#490](https://github.com/a2aproject/a2a-go/issues/490)) ([367f987](https://github.com/a2aproject/a2a-go/commit/367f987e7adb79c6c23ca7f6ede826683459ab30))


### Bug Fixes

* **a2aclient:** honor API key security scheme Location ([#497](https://github.com/a2aproject/a2a-go/issues/497)) ([c59beb5](https://github.com/a2aproject/a2a-go/commit/c59beb542bc289e4d0ed55913d0e4b1690ecfef7))
* **a2aclient:** honor configured HTTP authentication schemes ([#502](https://github.com/a2aproject/a2a-go/issues/502)) ([413de0c](https://github.com/a2aproject/a2a-go/commit/413de0c54d75f3b6c67a20ca9f23aff183bf6596))
* **a2aclient:** normalize service param keys set by the client and AuthInterceptor ([#479](https://github.com/a2aproject/a2a-go/issues/479)) ([96f4df0](https://github.com/a2aproject/a2a-go/commit/96f4df04259839356aa945017e5edfb209d73e1c))
* **a2aclient:** return JSON-RPC errors from non-200 responses ([#559](https://github.com/a2aproject/a2a-go/issues/559)) ([97f1fac](https://github.com/a2aproject/a2a-go/commit/97f1facfab517ab9f89b0041015e2d9fe2765e45))
* **a2acrypto:** reject malformed Unicode before signing ([#450](https://github.com/a2aproject/a2a-go/issues/450)) ([ec6cb14](https://github.com/a2aproject/a2a-go/commit/ec6cb14585166e9b85356b115ce3a70d1129eb79))
* **a2aevent:** preserve input-required history order ([#501](https://github.com/a2aproject/a2a-go/issues/501)) ([72f94a3](https://github.com/a2aproject/a2a-go/commit/72f94a30cb09130613a0af0361d73e76a9b87ca1))
* **a2aevent:** recover the whole artifact when it changes in place ([#485](https://github.com/a2aproject/a2a-go/issues/485)) ([4d61739](https://github.com/a2aproject/a2a-go/commit/4d61739ebfeedd95e7c6bb34214b3c14feb204f1))
* **a2a:** round-trip null data and nil raw parts through JSON ([#513](https://github.com/a2aproject/a2a-go/issues/513)) ([186decc](https://github.com/a2aproject/a2a-go/commit/186decc44b63443f355fa413f723f61580513e5d))
* **a2asrv:** make ServiceParams.With nil-safe ([#544](https://github.com/a2aproject/a2a-go/issues/544)) ([c6042b8](https://github.com/a2aproject/a2a-go/commit/c6042b8405c623c680c619658b8e0accf69b7d2a))
* **a2asrv:** preserve escaped tenant REST paths ([#514](https://github.com/a2aproject/a2a-go/issues/514), [#562](https://github.com/a2aproject/a2a-go/issues/562)) ([f86cf6c](https://github.com/a2aproject/a2a-go/commit/f86cf6c0f485b910829655cc41764f127fb488a8))
* **a2asrv:** preserve numeric precision in raw card ETags ([#546](https://github.com/a2aproject/a2a-go/issues/546)) ([18c2e72](https://github.com/a2aproject/a2a-go/commit/18c2e7274ebab41d1b91e21a2060eb21b05da509))
* **a2asrv:** reject HEAD before creating task subscriptions ([#481](https://github.com/a2aproject/a2a-go/issues/481)) ([e641e3c](https://github.com/a2aproject/a2a-go/commit/e641e3c29902c3228292aebe9c835b82501d1d12))
* **a2asrv:** split comma-separated A2A-Extensions values ([#519](https://github.com/a2aproject/a2a-go/issues/519)) ([db83820](https://github.com/a2aproject/a2a-go/commit/db838203cd8561b75509c4d3e8c2b57cb4e11f1d)), closes [#516](https://github.com/a2aproject/a2a-go/issues/516)
* **a2av0:** keep security schemes and v0.3 interface in extended agent cards ([#558](https://github.com/a2aproject/a2a-go/issues/558)) ([196d4bb](https://github.com/a2aproject/a2a-go/commit/196d4bbfa1df615b56e2d082dffe0f03daf34bbe)), closes [#556](https://github.com/a2aproject/a2a-go/issues/556)
* **client:** accept cached status and artifact stream events ([#508](https://github.com/a2aproject/a2a-go/issues/508)) ([ea78132](https://github.com/a2aproject/a2a-go/commit/ea78132902dec2079242489c27942177bc008adc))
* **client:** honor streaming interceptor error recovery ([#507](https://github.com/a2aproject/a2a-go/issues/507)) ([737b626](https://github.com/a2aproject/a2a-go/commit/737b626ae87515fa995347502f387fd352538d3d))
* **client:** keep propagated tenants local to each call ([#495](https://github.com/a2aproject/a2a-go/issues/495)) ([0eaf017](https://github.com/a2aproject/a2a-go/commit/0eaf0170bab30e3ba0cbe2e4b6007ce7f7b780fc))
* **client:** preserve escaped REST path segments ([#488](https://github.com/a2aproject/a2a-go/issues/488)) ([8880d8f](https://github.com/a2aproject/a2a-go/commit/8880d8fd244e9637164f5bb757ccb51ecf8d0828))
* compare and send A2A-Version as Major.Minor ([#555](https://github.com/a2aproject/a2a-go/issues/555)) ([b5ea753](https://github.com/a2aproject/a2a-go/commit/b5ea75313df9c915f0541925f4f4b00b8943e287))
* don't fail CancelTask when the canceled execution ends first ([#521](https://github.com/a2aproject/a2a-go/issues/521)) ([1613ae6](https://github.com/a2aproject/a2a-go/commit/1613ae6eb470f3a21c0954becc6319f7de13151e)), closes [#518](https://github.com/a2aproject/a2a-go/issues/518)
* don't move a task to FAILED when cancelation retries run out ([#522](https://github.com/a2aproject/a2a-go/issues/522)) ([247933b](https://github.com/a2aproject/a2a-go/commit/247933b5ea288ff09fa81798512ba7bb2fa0d646))
* **jsonrpc:** return empty result for successful push config deletion ([#525](https://github.com/a2aproject/a2a-go/issues/525)) ([42d0738](https://github.com/a2aproject/a2a-go/commit/42d07388ffced9d1a206fa3990fe28e76520800f))
* pass CancelTask metadata over REST ([#520](https://github.com/a2aproject/a2a-go/issues/520)) ([a104b2e](https://github.com/a2aproject/a2a-go/commit/a104b2e4087d35f912ef5a698e2610af65c5a4db)), closes [#517](https://github.com/a2aproject/a2a-go/issues/517)
* **pbconv:** preserve JSON data part values ([#503](https://github.com/a2aproject/a2a-go/issues/503)) ([7c040e0](https://github.com/a2aproject/a2a-go/commit/7c040e07379f73fb2588dc04540b94cb0a745806))
* **pbconv:** send pkceRequired for authorization code flows ([#542](https://github.com/a2aproject/a2a-go/issues/542)) ([cb2c30b](https://github.com/a2aproject/a2a-go/commit/cb2c30b3e62b34062214f18e364f195abbf31bb3))
* **push:** cap push notification configs per task ([#405](https://github.com/a2aproject/a2a-go/issues/405)) ([6bb5a68](https://github.com/a2aproject/a2a-go/commit/6bb5a688cbce3f8d3257b8ec6135f9c9d095bfd4))
* report executions or cancelations in progress, and messages to terminal tasks in cluster mode, as UnsupportedOperation ([#552](https://github.com/a2aproject/a2a-go/issues/552)) ([ece71bc](https://github.com/a2aproject/a2a-go/commit/ece71bc039803d91637b45475d11b47c67ceb782))
* **sse:** ignore a leading UTF-8 byte order mark ([#511](https://github.com/a2aproject/a2a-go/issues/511)) ([248f628](https://github.com/a2aproject/a2a-go/commit/248f628fc653524143e14e17cdfe32985fb639d0))
* **taskexec:** keep the error when broadcasting an event fails ([#536](https://github.com/a2aproject/a2a-go/issues/536)) ([636fa9f](https://github.com/a2aproject/a2a-go/commit/636fa9f9c49f867c32340b09d5caf88bdc4ba28e))
* **taskexec:** report canceler panics during concurrent cancelation ([#535](https://github.com/a2aproject/a2a-go/issues/535)) ([7ffc680](https://github.com/a2aproject/a2a-go/commit/7ffc6801ba1264b24bc01923e4bcd29682b5810f))
* **taskexec:** skip heartbeats for non-positive intervals ([#543](https://github.com/a2aproject/a2a-go/issues/543)) ([c4158ae](https://github.com/a2aproject/a2a-go/commit/c4158aea8443a55b913ce2bc44666b2228a0853a))
* **taskexec:** wait for the cancelation result of input-required tasks ([#560](https://github.com/a2aproject/a2a-go/issues/560)) ([3194abe](https://github.com/a2aproject/a2a-go/commit/3194abeb8c3d65de32fcc18c5147bbfa57d81f94))

## [2.7.0](https://github.com/a2aproject/a2a-go/compare/v2.6.0...v2.7.0) (2026-10-21)


### Features

* add input mode validation ([#456](https://github.com/a2aproject/a2a-go/issues/456)) ([8c814be](https://github.com/a2aproject/a2a-go/commit/8c814be7ca6db3cc394db83148f3887f0752d8e9))
* extension point for snapshot materialization logic ([#449](https://github.com/a2aproject/a2a-go/issues/449)) ([4899045](https://github.com/a2aproject/a2a-go/commit/48990454bc4925a76d85f2ccc542a9576eec0f03))
* reject requests with unsupported A2A-Version ([#457](https://github.com/a2aproject/a2a-go/issues/457)) ([4226e74](https://github.com/a2aproject/a2a-go/commit/4226e7459929be04a20a30d3d67276d0b2d7876a))
* use application/a2a+json with Accept-based negotiation ([#465](https://github.com/a2aproject/a2a-go/issues/465)) ([a8caf47](https://github.com/a2aproject/a2a-go/commit/a8caf47aa4878b356d8673c4dcdbc544c2a1cfc3))


### Bug Fixes

* **a2a:** serialize task status timestamps in UTC ([#452](https://github.com/a2aproject/a2a-go/issues/452)) ([b657f33](https://github.com/a2aproject/a2a-go/commit/b657f339b2607a75b743ace00121addf7d83117a))
* decode application/a2a+json error responses in the REST client ([#448](https://github.com/a2aproject/a2a-go/issues/448)) ([3e1aa7f](https://github.com/a2aproject/a2a-go/commit/3e1aa7fa38015722bf03dce19b025aee729177bf))
* **errordetails:** handle nil Value in Typed.MarshalJSON ([#474](https://github.com/a2aproject/a2a-go/issues/474)) ([73c49ac](https://github.com/a2aproject/a2a-go/commit/73c49aceb46064ca33c464270517e0db8bfd715a))
* **grpc:** forward next_page_token in push config list responses ([#455](https://github.com/a2aproject/a2a-go/issues/455)) ([7210014](https://github.com/a2aproject/a2a-go/commit/721001455933970829ee631c2f19d6d423d9f43e))
* **grpc:** keep caller metadata when attaching service params ([#476](https://github.com/a2aproject/a2a-go/issues/476)) ([f01e895](https://github.com/a2aproject/a2a-go/commit/f01e895d9e9795ef49b04b9a5d42b65e4417702e))
* honor a2a+json Content Type when Accept is */* or missing ([#468](https://github.com/a2aproject/a2a-go/issues/468)) ([2169266](https://github.com/a2aproject/a2a-go/commit/2169266362192bece70de568194c5bc84c1b84b4))
* reject trailing data after the JSON body ([#453](https://github.com/a2aproject/a2a-go/issues/453)) ([e85760e](https://github.com/a2aproject/a2a-go/commit/e85760e87ce007bfbd02e38374a4ce2fc2037fe3))
* **rest:** map non-A2A HTTP error responses by status code ([#471](https://github.com/a2aproject/a2a-go/issues/471)) ([4baba5f](https://github.com/a2aproject/a2a-go/commit/4baba5f7edf0362404868fd8ff20ad758dea4006))
* return plain error when streaming fails before the first event ([#463](https://github.com/a2aproject/a2a-go/issues/463)) ([cf62533](https://github.com/a2aproject/a2a-go/commit/cf625334b8590a1a9dc2e7a85bcafe268f9028ec))
* **taskstate:** reject unknown task state values on unmarshal and REST status param ([#404](https://github.com/a2aproject/a2a-go/issues/404)) ([534a60f](https://github.com/a2aproject/a2a-go/commit/534a60fc0163a963e3577211cede46290ff3f562))

## [2.6.0](https://github.com/a2aproject/a2a-go/compare/v2.5.0...v2.6.0) (2026-09-25)


### Features

* **a2acrypto:** add AgentCard JWS signing and verification (fixes [#141](https://github.com/a2aproject/a2a-go/issues/141)) ([#368](https://github.com/a2aproject/a2a-go/issues/368)) ([b03b830](https://github.com/a2aproject/a2a-go/commit/b03b830d43ea8924d3c8006fc1d7a5715478f550))
* **itk:** use shared scenarios ([#429](https://github.com/a2aproject/a2a-go/issues/429)) ([e54a070](https://github.com/a2aproject/a2a-go/commit/e54a070b4435c76b4b99795eb7ab319037a3bab4))


### Bug Fixes

* a2acrypto canonicalization and refactoring ([#441](https://github.com/a2aproject/a2a-go/issues/441)) ([012cc74](https://github.com/a2aproject/a2a-go/commit/012cc74900780787f7b71540978aae3c87782296))
* **a2asrv:** return spec error codes for terminal and parked tasks ([#438](https://github.com/a2aproject/a2a-go/issues/438)) ([#442](https://github.com/a2aproject/a2a-go/issues/442)) ([a2f11cb](https://github.com/a2aproject/a2a-go/commit/a2f11cbe7bcf05e15d6443bc92c9775becc629c9))
* align ListTasks timestamp query parameter ([#425](https://github.com/a2aproject/a2a-go/issues/425)) ([621e01e](https://github.com/a2aproject/a2a-go/commit/621e01ee5537a5eb414f8f1768cb1c8bea4ca75b))
* **ci:** skip scheduled nightly workflows on forks ([#427](https://github.com/a2aproject/a2a-go/issues/427)) ([03b1f84](https://github.com/a2aproject/a2a-go/commit/03b1f8483cc9cbdd3e95567100d95c5509687eb5)), closes [#426](https://github.com/a2aproject/a2a-go/issues/426)
* compare recovery timestamps by value ([#428](https://github.com/a2aproject/a2a-go/issues/428)) ([b3d23f5](https://github.com/a2aproject/a2a-go/commit/b3d23f5dc39cd3c2d74ab9d9c040a91e8f8c88a6))
* support ProtoJSON security requirement scopes in Agent Cards ([#437](https://github.com/a2aproject/a2a-go/issues/437)) ([76da16e](https://github.com/a2aproject/a2a-go/commit/76da16e668de714a18bcc726b2360880bece90a5))

## [2.5.0](https://github.com/a2aproject/a2a-go/compare/v2.4.0...v2.5.0) (2026-08-18)


### Features

* agent executor constructor helper ([#418](https://github.com/a2aproject/a2a-go/issues/418)) ([0f45c92](https://github.com/a2aproject/a2a-go/commit/0f45c92388ebdf88de6e5536234e97eb47a6d784))
* cli supports full agent card urls ([#413](https://github.com/a2aproject/a2a-go/issues/413)) ([d5d1cec](https://github.com/a2aproject/a2a-go/commit/d5d1cec20091eb8ed235128bb50712ee8aa3d42c)), closes [#412](https://github.com/a2aproject/a2a-go/issues/412)
* **cli:** polling fallback for servers which don't support streaming ([#419](https://github.com/a2aproject/a2a-go/issues/419)) ([b5b9f85](https://github.com/a2aproject/a2a-go/commit/b5b9f8548682141f5ae618cd5961bde77985335a))
* make agentcard resolver handler file:// ([#424](https://github.com/a2aproject/a2a-go/issues/424)) ([e1c3cc0](https://github.com/a2aproject/a2a-go/commit/e1c3cc0b5ffce301ce31efff7f9e3a553f898603))
* utilities for working with a2a events  ([#416](https://github.com/a2aproject/a2a-go/issues/416)) ([1b8cac7](https://github.com/a2aproject/a2a-go/commit/1b8cac7c391681c8049788f6bb683194e8d2c914))


### Bug Fixes

* added missing converters and made sure a2agrpc uses pbconv ([#421](https://github.com/a2aproject/a2a-go/issues/421)) ([579cff8](https://github.com/a2aproject/a2a-go/commit/579cff89f7bab361010249d0df3dea6c6e51f8e7))
* cli not parsing compat agent cards ([#415](https://github.com/a2aproject/a2a-go/issues/415)) ([bebdcee](https://github.com/a2aproject/a2a-go/commit/bebdceec0c744c462ae32182f3028518002a642c))
* handle negative historyLength as empty history request ([#393](https://github.com/a2aproject/a2a-go/issues/393)) ([f4d5882](https://github.com/a2aproject/a2a-go/commit/f4d588216b0c9520e94d571bab725c38ce23064c))
* **jsonrpc:** lenient decode of error.data to preserve server errors ([#386](https://github.com/a2aproject/a2a-go/issues/386)) ([497cbac](https://github.com/a2aproject/a2a-go/commit/497cbac9ce5e82d73614449687e6852e48696095))
* remove empty contextId check in proto converter ([#392](https://github.com/a2aproject/a2a-go/issues/392)) ([758c7a1](https://github.com/a2aproject/a2a-go/commit/758c7a13a657441c003d1b05a665c2c84b5ca7ac))
* **sse:** buffer REST SSE panicChan to avoid goroutine leak on client disconnect ([#396](https://github.com/a2aproject/a2a-go/issues/396)) ([ff6035b](https://github.com/a2aproject/a2a-go/commit/ff6035bd21e44bb3ee1bfa547885b8c08327fa01))
* **taskexec:** close event-queue reader on cancel early exits ([#409](https://github.com/a2aproject/a2a-go/issues/409)) ([14e41a9](https://github.com/a2aproject/a2a-go/commit/14e41a978b31e134ffa1170d8657f9dd98529aa3))

## [2.4.0](https://github.com/a2aproject/a2a-go/compare/v2.3.1...v2.4.0) (2026-07-28)


### Features

* provide generic pull event queue ([#354](https://github.com/a2aproject/a2a-go/issues/354)) ([6a48d4b](https://github.com/a2aproject/a2a-go/commit/6a48d4b5bb731b647d13ff61b0fefb21f053916b))
* **push:** push sender SSRF protection enabled by default (fixes [#373](https://github.com/a2aproject/a2a-go/issues/373)) ([#374](https://github.com/a2aproject/a2a-go/issues/374)) ([0a4f17a](https://github.com/a2aproject/a2a-go/commit/0a4f17a10e1c44ff9d578975259ed4286f53e01d))


### Bug Fixes

* **a2acompat/a2av0:** implement A2A v0.3 REST wire format ([#371](https://github.com/a2aproject/a2a-go/issues/371)) ([1ca80f9](https://github.com/a2aproject/a2a-go/commit/1ca80f9c98f24380ce6f81217d13620b5f8c8596)), closes [#370](https://github.com/a2aproject/a2a-go/issues/370)
* **a2asrv:** skip TaskID mismatch check when message has no task reference (fixes [#350](https://github.com/a2aproject/a2a-go/issues/350)) ([#359](https://github.com/a2aproject/a2a-go/issues/359)) ([8c0dd99](https://github.com/a2aproject/a2a-go/commit/8c0dd999621972e04fe6574c68cfbd5d25d4b20e))
* allow empty request bodies and enable GET method for task subscriptions ([#381](https://github.com/a2aproject/a2a-go/issues/381)) ([8363365](https://github.com/a2aproject/a2a-go/commit/83633656f6bb7fc7af9e924be291f3a43e3285be)), closes [#380](https://github.com/a2aproject/a2a-go/issues/380)
* **cli:** emit non-null required Agent Card list fields in synthesized card (fixes [#369](https://github.com/a2aproject/a2a-go/issues/369)) ([#372](https://github.com/a2aproject/a2a-go/issues/372)) ([0640869](https://github.com/a2aproject/a2a-go/commit/0640869da817345db17ae5cafcab1717ecfbc170))
* **eventqueue:** add JSON marshal/unmarshal to Message so events survive roundtrip (fixes [#349](https://github.com/a2aproject/a2a-go/issues/349)) ([#360](https://github.com/a2aproject/a2a-go/issues/360)) ([d52d5a1](https://github.com/a2aproject/a2a-go/commit/d52d5a1a78b7d1f2ae628e689a8aabdb87209eab))
* itk grpc compatibility for v0.3 SDKs ([#367](https://github.com/a2aproject/a2a-go/issues/367)) ([11340a7](https://github.com/a2aproject/a2a-go/commit/11340a78b83246e70ce792e914a2321acbe9d09c))
* ListTaskshistoryLength missing  ([8b91364](https://github.com/a2aproject/a2a-go/commit/8b91364b50987462f9e949b5cef206523dcc254e))
* ListTaskshistoryLength missing (issue [#355](https://github.com/a2aproject/a2a-go/issues/355)) ([#361](https://github.com/a2aproject/a2a-go/issues/361)) ([8b91364](https://github.com/a2aproject/a2a-go/commit/8b91364b50987462f9e949b5cef206523dcc254e))
* **taskstore,push:** enforce cross-tenant authorization on Get and push config stores ([#357](https://github.com/a2aproject/a2a-go/issues/357)) ([a9f9c64](https://github.com/a2aproject/a2a-go/commit/a9f9c64708c472e13e290d06a231d799fb8e9c0d))

## [2.3.1](https://github.com/a2aproject/a2a-go/compare/v2.3.0...v2.3.1) (2026-05-13)


### Bug Fixes

* workqueue implementation missed events ([#340](https://github.com/a2aproject/a2a-go/issues/340)) ([d1b9a6b](https://github.com/a2aproject/a2a-go/commit/d1b9a6bbc615b1c52bda8d922cceaf8a513419ed))

## [2.3.0](https://github.com/a2aproject/a2a-go/compare/v2.2.1...v2.3.0) (2026-05-12)


### Features

* add WithAgentInactivityTimeout option for terminating stalled a… ([#315](https://github.com/a2aproject/a2a-go/issues/315)) ([357bb11](https://github.com/a2aproject/a2a-go/commit/357bb110a0529cfdbc8cdba69b37d3932a4259c6))
* workqueue finalization ([#324](https://github.com/a2aproject/a2a-go/issues/324)) ([8b4bbf6](https://github.com/a2aproject/a2a-go/commit/8b4bbf6512ba67b73debe402ee7eed142ea6734f)), closes [#200](https://github.com/a2aproject/a2a-go/issues/200)


### Bug Fixes

* **a2acompat:** correct OAuth2 round-trip through compat producer/parser ([#337](https://github.com/a2aproject/a2a-go/issues/337)) ([4dfb802](https://github.com/a2aproject/a2a-go/commit/4dfb8025a0fba94bb43bd21004af614a4ea24eeb))
* make push config listing return correct json response ([#338](https://github.com/a2aproject/a2a-go/issues/338)) ([7c89490](https://github.com/a2aproject/a2a-go/commit/7c89490c01c85c93e2cd5e3b3ef2bb6004f88a8c))

## [2.2.1](https://github.com/a2aproject/a2a-go/compare/v2.2.0...v2.2.1) (2026-04-29)


### Bug Fixes

* compat package fixes ([#328](https://github.com/a2aproject/a2a-go/issues/328)) ([21e166c](https://github.com/a2aproject/a2a-go/commit/21e166cb7d023316d279810ba681347506b2e004))
* deserialize REST streaming error events into typed A2A errors ([#318](https://github.com/a2aproject/a2a-go/issues/318)) ([#319](https://github.com/a2aproject/a2a-go/issues/319)) ([8a250ad](https://github.com/a2aproject/a2a-go/commit/8a250ad08334029820904142f8f387f7934dcb64))
* extra query and fast client rejection in local executor ([#330](https://github.com/a2aproject/a2a-go/issues/330)) ([f307ca9](https://github.com/a2aproject/a2a-go/commit/f307ca926f84d6f31281d6c1cf5686b83c2ce415))
* task push notification configurations ([#329](https://github.com/a2aproject/a2a-go/issues/329)) ([c78fb4d](https://github.com/a2aproject/a2a-go/commit/c78fb4d38a918689fe9356ca36fb984e8e41954c))
* update error handling to match spec ([#327](https://github.com/a2aproject/a2a-go/issues/327)) ([1aa72ce](https://github.com/a2aproject/a2a-go/commit/1aa72ce1ef42e5414237332d171e5ebc5a740ebe))

## [2.2.0](https://github.com/a2aproject/a2a-go/compare/v2.1.0...v2.2.0) (2026-04-10)


### Features

* add tenant propagation ([#316](https://github.com/a2aproject/a2a-go/issues/316)) ([26d2ced](https://github.com/a2aproject/a2a-go/commit/26d2cedee0b81f9da28d693005835ef3041c91b7))
* cli ([#307](https://github.com/a2aproject/a2a-go/issues/307)) ([e04fc68](https://github.com/a2aproject/a2a-go/commit/e04fc68edbdb9fcf8fc963307b631dc3fcd7363d))


### Bug Fixes

* incorrect decoding of CreateTaskPushConfig request body ([#314](https://github.com/a2aproject/a2a-go/issues/314)) ([769dfe4](https://github.com/a2aproject/a2a-go/commit/769dfe4e9ecc16b37cf18f249d41c482e93dec55))

## [2.1.0](https://github.com/a2aproject/a2a-go/compare/v2.0.1...v2.1.0) (2026-04-01)


### Features

* observability improvements ([#295](https://github.com/a2aproject/a2a-go/issues/295)) ([0c90bc7](https://github.com/a2aproject/a2a-go/commit/0c90bc78f3f3828b524fe1035d238a3830e6cb6b))


### Bug Fixes

* blocking=true compatibility ([#305](https://github.com/a2aproject/a2a-go/issues/305)) ([8fbdbee](https://github.com/a2aproject/a2a-go/commit/8fbdbee04dec953c5dd9aae1ce83517bbadb0786)), closes [#301](https://github.com/a2aproject/a2a-go/issues/301)
* correct json discriminator keys ([#298](https://github.com/a2aproject/a2a-go/issues/298)) ([dfb4052](https://github.com/a2aproject/a2a-go/commit/dfb4052201d8db9ba5a854988caebd6d421bfd7f))
* correct json discriminator keys ([#300](https://github.com/a2aproject/a2a-go/issues/300)) ([b4471e6](https://github.com/a2aproject/a2a-go/commit/b4471e68a5ad082965793e8b557f45fd41675a6a))

## [2.0.1](https://github.com/a2aproject/a2a-go/compare/v2.0.0...v2.0.1) (2026-03-24)


### Features

* **a2acompat:** add HTTP+JSON REST support to a2av0 compat layer ([#280](https://github.com/a2aproject/a2a-go/issues/280)) ([bac00e7](https://github.com/a2aproject/a2a-go/commit/bac00e7a1a6974eb62feded3637d661624534f58))
* agent executor cleaner ([#276](https://github.com/a2aproject/a2a-go/issues/276)) ([9c95980](https://github.com/a2aproject/a2a-go/commit/9c95980a0764f263872b9d10e4ce75984f4b6756))


### Bug Fixes

* ensure correct concurrent cancellation results ([#287](https://github.com/a2aproject/a2a-go/issues/287)) ([d0f8981](https://github.com/a2aproject/a2a-go/commit/d0f8981fa1b81d8e0aa09df8db6ad044387ba8b4)), closes [#245](https://github.com/a2aproject/a2a-go/issues/245)


### Documentation

* **a2aclient:** add Example_* test functions for pkg.go.dev documentation ([#263](https://github.com/a2aproject/a2a-go/issues/263)) ([f8dae97](https://github.com/a2aproject/a2a-go/commit/f8dae97f47c11ad7a8327a85de592cde95d7083d))
* update diagrams, docs and instructions ([#289](https://github.com/a2aproject/a2a-go/issues/289)) ([ed33c7a](https://github.com/a2aproject/a2a-go/commit/ed33c7a5ed98a64cffaa1181d8493d0dfb550702))

## [1.0.0](https://github.com/a2aproject/a2a-go/compare/v1.0.0-alpha.3...v1.0.0) (2026-03-17)


### Features

* implement the new rest error handling ([#282](https://github.com/a2aproject/a2a-go/issues/282)) ([a3bda30](https://github.com/a2aproject/a2a-go/commit/a3bda30ccd6258c9f3af3e88e483f11213f2f2bf))
* use v2 suffix for module ID and provide compat support ([#270](https://github.com/a2aproject/a2a-go/issues/270)) ([dd1b6ba](https://github.com/a2aproject/a2a-go/commit/dd1b6ba1a32aac7b8051c9a9be9da5f661a7f443)), closes [#250](https://github.com/a2aproject/a2a-go/issues/250)


### Bug Fixes

* a2asrv jsonrpc Content-Type ([#265](https://github.com/a2aproject/a2a-go/issues/265)) ([2568a46](https://github.com/a2aproject/a2a-go/commit/2568a4609b59dedbece4f324d5829ba9160d3e24))
* bugs before going from alpha ([#279](https://github.com/a2aproject/a2a-go/issues/279)) ([b1f055c](https://github.com/a2aproject/a2a-go/commit/b1f055ce0fbd90295b9e9ce91dc6ae92f6618cd5))
* GetTaskRequest nil pointer assignment check ([#258](https://github.com/a2aproject/a2a-go/issues/258)) ([440bb79](https://github.com/a2aproject/a2a-go/commit/440bb793d8fb2e4a6cde8c2cfb43ff4c5235943b))
* inject headers into service params ([#277](https://github.com/a2aproject/a2a-go/issues/277)) ([d33f3bd](https://github.com/a2aproject/a2a-go/commit/d33f3bd9c2e18b4d45995dc0bbf4f76e44a729bd)), closes [#275](https://github.com/a2aproject/a2a-go/issues/275)
* propagate cancelation signal using task store ([#272](https://github.com/a2aproject/a2a-go/issues/272)) ([5e1d462](https://github.com/a2aproject/a2a-go/commit/5e1d4625242b918bc40e513617c23c63308ce2fb)), closes [#245](https://github.com/a2aproject/a2a-go/issues/245)
* regenerate spec and fix returnImmediately ([#284](https://github.com/a2aproject/a2a-go/issues/284)) ([2eee0b9](https://github.com/a2aproject/a2a-go/commit/2eee0b9a0008a4f61a1ddea034f9f0e10897ae05))
* task modified after save ([#266](https://github.com/a2aproject/a2a-go/issues/266)) ([c15febe](https://github.com/a2aproject/a2a-go/commit/c15febe52b1c856c4e7aa0d8b55478f9523efdf0))
* taskupdater result mutable ([#274](https://github.com/a2aproject/a2a-go/issues/274)) ([6038d92](https://github.com/a2aproject/a2a-go/commit/6038d92c6709d352c9496f2c3973f1a9da730bb0))
* update pushsender ([#256](https://github.com/a2aproject/a2a-go/issues/256)) ([5f7a594](https://github.com/a2aproject/a2a-go/commit/5f7a594a85a1653ba8d41a7fc0f0924cef8f6b3d))
* use enum values as in the spec ([#261](https://github.com/a2aproject/a2a-go/issues/261)) ([eb98981](https://github.com/a2aproject/a2a-go/commit/eb98981e2fd6b698925200bc02fef52b9c75288f)), closes [#251](https://github.com/a2aproject/a2a-go/issues/251)


### Documentation

* **a2asrv:** add Example_* test functions for pkg.go.dev documentation ([#262](https://github.com/a2aproject/a2a-go/issues/262)) ([7888e37](https://github.com/a2aproject/a2a-go/commit/7888e3704df17222376eda1bfbc876a06ea6d665))
* add example tests a2a ([#240](https://github.com/a2aproject/a2a-go/issues/240)) ([4fe08a9](https://github.com/a2aproject/a2a-go/commit/4fe08a95d47e2c85e642775a3eac2a363ecdb323))

## [1.0.0-alpha.3](https://github.com/a2aproject/a2a-go/compare/v1.0.0-alpha.2...v1.0.0-alpha.3) (2026-02-27)

### Bug Fixes

* `a2a.Part` metadata handling fixed.

## [1.0.0-alpha.2](https://github.com/a2aproject/a2a-go/compare/v1.0.0-alpha...v1.0.0-alpha.2) (2026-02-27)

Versioning is introduced on the SDK level, the new version is `github.com/a2aproject/a2a-go/v1`.

### Features

* gRPC protocol binding uses standard `google.rpc.ErrorInfo` for error details.
* `a2asrv.NewTenantRESTHandler` provides a utility for setting up multi-tenant deplyments.
* `a2a.Task` snapshot is emitted as the first event on task resubscription.
* `REST` transport supports configurable keep-alive and panic recovery for SSE connections.
* `a2asrv.WithCapabilityChecks` handler option rejecting requests for which no support is declared in `a2a.AgentCapabilities`.
* `a2acompat` works against the old `github.com/a2aproject/a2a-go` library and provides adapters for common dependencies.
* Compatibility handling of extensions header. 

### Bug Fixes

* JSONRPC handler request scope is not terminated when panic is recovered during SSE streaming.
* Correct `HistoryLength` handling for 0 and nil cases.

## [1.0.0-alpha](https://github.com/a2aproject/a2a-go/compare/v0.3.7...v1.0.0-alpha) (2026-02-23)

### Features
Implements A2A spec [1.0-rc revision](https://github.com/a2aproject/A2A/blob/629190aea9fe5838bb712008e6d24156680af197/specification/a2a.proto) with JSONRPC and gRPC protocol bindings.

### Non-breaking changes

* `a2aclient.Factory` implements protocol version negotiation.
* New errors added: `ExtensionSupportRequiredError` and `VersionNotSupportedError`.
* Client sends `A2A-Version` header.
* ListTasks RPC implementation.
* `a2a` package provides `Part` constructor functions.

### Spec-specific breaking changes

In addition to breaking core type changes updates:

* Agent output validations: task must be the first event emitted by AgentExecutor, artifact parts must be non-empty. 
* `Final` field removed from `TaskStatusUpdateEvent`, state is used to determine whether event is final.
* RPCs renamed: TaskSubscription -> SubscribeToTask, GetAgentCard -> GetExtendedAgentCard.
* JSONRPC uses the same method naming as gRPC.

### SDK breaking changes:

For motivation behind some of the changes refer to [the change announcement](https://github.com/a2aproject/a2a-go/discussions/205).

* `a2asrv.AgentExecutor` changes: `Execute` and `Cancel` now return `iter.Seq2[a2a.Event, error]` instead of writing events to a queue.
* `a2asrv/taskstore` package gets introduced with `TaskStore` interface and the the default in-memory implementation.
* `a2a.TaskVersion` gets moved to `a2asrv/taskstore`.
* `TaskStore.Save` method gets replaced with separate `Create` and `Update` methods.
* `TaskStore.Update` is called with `a2a.Event` set to user `a2a.Message` on task history update.
* `TaskStore.Get` return types is `taskstore.StoredTask` which is (task, version) pair.
* `eventqueue.Queue` gets replaced with separate `eventqueue.Reader` and `eventqueue.Writer`. `eventqueue.Manager` methods updated appropriately.
* `eventqueue.Message` gets introduced for grouping `a2a.Task`, `taskstore.TaskVersion` and `a2a.ProtocolVersion`. 
* `a2aclient.CallInterceptor` and `a2asrv.CallInterceptor` can now return a value from `Before` to return a result without performing the actual call.
* `a2aclient.WithInterceptors` gets renamed to `a2aclient.WithCallInterceptors` and `a2asrv.WithCallInterceptor` gets renamed to `a2asrv.WithCallInterceptors` and takes vararg so that methods are consistent with each other.
* `a2asrv.User` get changed from an interface to a struct with an `Attributes map[string]any` field.
* `a2asrv.RequestContext` gets renamed into `a2asrv.ExecutorContext`. `User` and `ServiceParams` are added to the struct, these should be used intead of `CallContext`.
* `a2asrv.ReqMeta` and `a2aclient.CallMeta` are renamed to `ServiceParams`.
* `a2asrv.PushSender` and `a2asrv.PushConfigStore` are moved to `a2asrv/push`.
* `a2aclient.ServiceParams` are now passed explicitly to `a2aclient.Transport`.
* Methods which attach something to `context.Context` start with `Attach` prefix, methods used to create constructor-function options start with `With`. 
* `a2aclient.NewStaticServiceParamsInjector` replaced with `a2aclient.AttachServiceParams` for sending request headers.
* gRPC transport for `a2aclient` was moved to `a2agrpc` package. This removes gRPC as the mandatory dependency from the client.  

### v0.3 compatibility:

Backward compatibility implementation as discussed in [A2A spec repo](https://github.com/a2aproject/A2A/discussions/1416) is provided by `github.com/a2aproject/a2a-go/a2acompat/a2av0` package.

`a2agrpc` and `a2apb` are versioned, where `v0` contains mappers from `v0.3.6` types to core types, and `v1` implements the latest protocol version.

For an example backward-compatibility setup refer to [e2e/compat](https://github.com/a2aproject/a2a-go/blob/release/spec-v1/e2e/compat/compat_test.go).

## [0.3.7](https://github.com/a2aproject/a2a-go/compare/v0.3.6...v0.3.7) (2026-02-20)


### Features

* implement tasks/list RPC ([#210](https://github.com/a2aproject/a2a-go/issues/210)) ([6e04698](https://github.com/a2aproject/a2a-go/commit/6e04698e63d4cb7d67a2aed700babd9bd6664b51))
* retry cancelations ([#222](https://github.com/a2aproject/a2a-go/issues/222)) ([3057474](https://github.com/a2aproject/a2a-go/commit/30574743207ae68a96588fc81926ad7de3d9887e))


### Bug Fixes

* handle internal error: tck failure ([#186](https://github.com/a2aproject/a2a-go/issues/186)) ([b55fbfd](https://github.com/a2aproject/a2a-go/commit/b55fbfd6417fb48a89dd838611f35a6899d17e12))
* **sse:** support data: prefix without space ([#188](https://github.com/a2aproject/a2a-go/issues/188)) ([6657a6d](https://github.com/a2aproject/a2a-go/commit/6657a6dc3b6872d425f03d6f340b7c1a82c55810)), closes [#162](https://github.com/a2aproject/a2a-go/issues/162)


## [0.3.6](https://github.com/a2aproject/a2a-go/compare/v0.3.5...v0.3.6) (2026-01-30)


### Features

* callinterceptor supports payload override ([#177](https://github.com/a2aproject/a2a-go/issues/177)) ([baf66d8](https://github.com/a2aproject/a2a-go/commit/baf66d81f7d27e42dd2b4e28bd80b9f9a5f441e6))
* callinterceptor supports payload override-client ([#181](https://github.com/a2aproject/a2a-go/issues/181)) ([1d74565](https://github.com/a2aproject/a2a-go/commit/1d74565274004ebc0cffa5cc4cf829d44e836abb))
* custom errors ([#180](https://github.com/a2aproject/a2a-go/issues/180)) ([2152258](https://github.com/a2aproject/a2a-go/commit/215225853305214f2dc868d8b69cf734e2b271ca))
* custom panic handler ([#185](https://github.com/a2aproject/a2a-go/issues/185)) ([d3af3bf](https://github.com/a2aproject/a2a-go/commit/d3af3bf4b7651116369518c80c099dc51a2f0e65))
* db-backend cluster setup ([#133](https://github.com/a2aproject/a2a-go/issues/133)) ([4f7471c](https://github.com/a2aproject/a2a-go/commit/4f7471c3dad2ede7c6fabe1f2d33b6afed55cc54)), closes [#115](https://github.com/a2aproject/a2a-go/issues/115)
* extension utilities ([#165](https://github.com/a2aproject/a2a-go/issues/165)) ([6c78425](https://github.com/a2aproject/a2a-go/commit/6c7842516e84ac2a1985ef828910357e00d4cff9))


### Bug Fixes

* add opt-in keep-alive. Fixes [#168](https://github.com/a2aproject/a2a-go/issues/168) ([#171](https://github.com/a2aproject/a2a-go/issues/171)) ([64880fc](https://github.com/a2aproject/a2a-go/commit/64880fcf19e58c8237905206b191ff08b6aaa365))
* reflect origin if provided when serving public agentcard ([#183](https://github.com/a2aproject/a2a-go/issues/183)) ([535bb1f](https://github.com/a2aproject/a2a-go/commit/535bb1f014c243eb69d5b0ab370fa883ca0fc8cf)), closes [#174](https://github.com/a2aproject/a2a-go/issues/174)


## [0.3.5](https://github.com/a2aproject/a2a-go/compare/v0.3.4...v0.3.5) (2026-01-23)


### Bug Fixes

* added MessageSendParams validations in handleSendMessage ([#160](https://github.com/a2aproject/a2a-go/issues/160)) ([1c66cb3](https://github.com/a2aproject/a2a-go/commit/1c66cb395c71ba02f8cb60ed2abdce6b8246e0f4))
* Address default blocking for JSONRpc server ([#156](https://github.com/a2aproject/a2a-go/issues/156)) ([5a5b403](https://github.com/a2aproject/a2a-go/commit/5a5b40338a7d35f52d06482014a4436cfee3d036))
* final event overriding task failure event ([#172](https://github.com/a2aproject/a2a-go/issues/172)) ([8a97b84](https://github.com/a2aproject/a2a-go/commit/8a97b849e4e631c3f61bb18976d6cba4b4a0ce60))
* return correct jsonrpc errors ([#161](https://github.com/a2aproject/a2a-go/issues/161)) ([950ce82](https://github.com/a2aproject/a2a-go/commit/950ce82b9635c923b2d2735d7b4a8f2d45ac5388))
* return the root cause of the error. Fixes [#167](https://github.com/a2aproject/a2a-go/issues/167) ([#169](https://github.com/a2aproject/a2a-go/issues/169)) ([b699c67](https://github.com/a2aproject/a2a-go/commit/b699c67172ca578452285a03f9a12870be0f93d4))
* wrong field set as meta ([#164](https://github.com/a2aproject/a2a-go/issues/164)) ([2173f5e](https://github.com/a2aproject/a2a-go/commit/2173f5e324eed39e80e2cd133209b2036969cf70)), closes [#163](https://github.com/a2aproject/a2a-go/issues/163)

## [0.3.4](https://github.com/a2aproject/a2a-go/compare/v0.3.3...v0.3.4) (2026-01-14)


### Features

* introduce and integrate TaskVersion ([#127](https://github.com/a2aproject/a2a-go/issues/127)) ([5cf0332](https://github.com/a2aproject/a2a-go/commit/5cf0332a9d049648a9d116a412703678decada72))
* taskstore list ([#126](https://github.com/a2aproject/a2a-go/issues/126)) ([9987486](https://github.com/a2aproject/a2a-go/commit/9987486f6d049be709f49d044df18afd7e17cbb9))
* taskstore pagination ([#136](https://github.com/a2aproject/a2a-go/issues/136)) ([fffb4d4](https://github.com/a2aproject/a2a-go/commit/fffb4d45c57c8cf2081fcbc95151a7a5a152407d))
* workqueue ([#132](https://github.com/a2aproject/a2a-go/issues/132)) ([dcc3a89](https://github.com/a2aproject/a2a-go/commit/dcc3a893b05fde7dc2593ff32002fd673f4a6b0d)), closes [#115](https://github.com/a2aproject/a2a-go/issues/115)


### Bug Fixes

* nil parts must be empty array when encoded to JSON  ([#140](https://github.com/a2aproject/a2a-go/issues/140)) ([049190c](https://github.com/a2aproject/a2a-go/commit/049190c4cde20bd12313ee5cb451440b77c980cc))
* provide request-level metadata in RequestContext ([#152](https://github.com/a2aproject/a2a-go/issues/152)) ([bf3096c](https://github.com/a2aproject/a2a-go/commit/bf3096c9babf0046d7c8f837bf9c0692a6786f99))
* **sse:** increase buffer size for large SSE payloads ([#149](https://github.com/a2aproject/a2a-go/issues/149)) ([1287239](https://github.com/a2aproject/a2a-go/commit/1287239a8378f09ec2dd0e7e57704645ed207c9d))

## [0.3.3](https://github.com/a2aproject/a2a-go/compare/v0.3.2...v0.3.3) (2025-12-08)


### Features

* allow creating grpc transport from service client ([#117](https://github.com/a2aproject/a2a-go/issues/117)) ([e95c064](https://github.com/a2aproject/a2a-go/commit/e95c0644be3f25976994879ecbd064a20c8e80f6))
* concurrency control ([#110](https://github.com/a2aproject/a2a-go/issues/110)) ([4e8bcc1](https://github.com/a2aproject/a2a-go/commit/4e8bcc106872b74ce871828e85f774bc27df8195))


### Bug Fixes

* increase default timeout on jsonrpc client to account for streaming ([#134](https://github.com/a2aproject/a2a-go/issues/134)) ([6d7290b](https://github.com/a2aproject/a2a-go/commit/6d7290b35491aab2d121b61b059f7b5e06e5052b)), closes [#125](https://github.com/a2aproject/a2a-go/issues/125)
* make log package capture the source properly ([#112](https://github.com/a2aproject/a2a-go/issues/112)) ([0ec064d](https://github.com/a2aproject/a2a-go/commit/0ec064d000af0a4a34bf4957ccf5014c61f2a60d))
* return a task in failed state as a result ([#114](https://github.com/a2aproject/a2a-go/issues/114)) ([80e20aa](https://github.com/a2aproject/a2a-go/commit/80e20aa7a01a611e1bf6a2093ceb69bae2e806ff))


### Documentation

* Added CONTRIBUTING.md. ([#119](https://github.com/a2aproject/a2a-go/issues/119)) ([f666ec6](https://github.com/a2aproject/a2a-go/commit/f666ec6aa08c522e93f0351ae8014175ebe13296))

## [0.3.2](https://github.com/a2aproject/a2a-go/compare/v0.3.1...v0.3.2) (2025-11-14)


### Bug Fixes

* allow request meta extension and hide mistakenly exported type ([#106](https://github.com/a2aproject/a2a-go/issues/106)) ([46fa0cb](https://github.com/a2aproject/a2a-go/commit/46fa0cb89d3af2690aed1a65e5f43191db3cd727))

## [0.3.1](https://github.com/a2aproject/a2a-go/compare/v0.3.0...v0.3.1) (2025-11-13)


### Bug Fixes

* nil meta becomes empty struct in send message conversion ([#105](https://github.com/a2aproject/a2a-go/issues/105)) ([60d3fcb](https://github.com/a2aproject/a2a-go/commit/60d3fcb0ef74271a12c0b035aa779fd573760a45))
* remove keep-alive messages ([#100](https://github.com/a2aproject/a2a-go/issues/100)) ([493e497](https://github.com/a2aproject/a2a-go/commit/493e49785b3e7ec8512addf20d44ea7810d5f387))
* use UUIDv7 in type ID generators ([#102](https://github.com/a2aproject/a2a-go/issues/102)) ([3a809ea](https://github.com/a2aproject/a2a-go/commit/3a809eaf262d28dd96a5ac0ace39f90fc7af346e)), closes [#101](https://github.com/a2aproject/a2a-go/issues/101)

## 0.3.0 (2025-11-04)


### Features

* add JSON-RPC client transport implementation ([#79](https://github.com/a2aproject/a2a-go/issues/79)) ([1690088](https://github.com/a2aproject/a2a-go/commit/16900888cf3e84822b84611a8b85aefab7d1044f))
* agent card resolver ([#48](https://github.com/a2aproject/a2a-go/issues/48)) ([0951293](https://github.com/a2aproject/a2a-go/commit/0951293e320a35202d2ca51a1761adb6e769419a))
* blocking flag handling ([#97](https://github.com/a2aproject/a2a-go/issues/97)) ([f7aa465](https://github.com/a2aproject/a2a-go/commit/f7aa4653452b4f845facf237802ee9ab0e52846f)), closes [#96](https://github.com/a2aproject/a2a-go/issues/96)
* client API proposal ([#32](https://github.com/a2aproject/a2a-go/issues/32)) ([b6ca54f](https://github.com/a2aproject/a2a-go/commit/b6ca54fa76f3a6d9c90e89d0dd7569442a1e9149))
* client auth interceptor ([#90](https://github.com/a2aproject/a2a-go/issues/90)) ([25b9aae](https://github.com/a2aproject/a2a-go/commit/25b9aae1cdb6dece5c2b6cdb32716e4d2ebbd021))
* client interceptor invocations ([#51](https://github.com/a2aproject/a2a-go/issues/51)) ([3e9f2ae](https://github.com/a2aproject/a2a-go/commit/3e9f2aef25c67a0cef56823b5f282a11cea59bb6))
* core types JSON codec ([#42](https://github.com/a2aproject/a2a-go/issues/42)) ([c5b3982](https://github.com/a2aproject/a2a-go/commit/c5b3982a41aa01c428ad0e3b56aadc99157b23ee))
* define core types and interfaces ([#16](https://github.com/a2aproject/a2a-go/issues/16)) ([69b96ea](https://github.com/a2aproject/a2a-go/commit/69b96ea0715cbdefe6d22f08e3fb0a11755f9476))
* disallow custom types and circular refs in Metadata ([#43](https://github.com/a2aproject/a2a-go/issues/43)) ([53bc928](https://github.com/a2aproject/a2a-go/commit/53bc9283dddd591a3563e6b1ea070b1972967bfa))
* get task implementation ([#59](https://github.com/a2aproject/a2a-go/issues/59)) ([f74d854](https://github.com/a2aproject/a2a-go/commit/f74d85423c678a907ae3a0f95cdb94ae3f2ebe1e))
* grpc authenticated agent card and producer utils ([#85](https://github.com/a2aproject/a2a-go/issues/85)) ([9d82f31](https://github.com/a2aproject/a2a-go/commit/9d82f31874995065d2dac2afbb5c408ab9a42fc8)), closes [#82](https://github.com/a2aproject/a2a-go/issues/82)
* grpc client transport ([#66](https://github.com/a2aproject/a2a-go/issues/66)) ([fee703e](https://github.com/a2aproject/a2a-go/commit/fee703e5d87e1c48fffe8138d8b57c1f37556bb8))
* grpc code generation from A2A .proto spec ([#11](https://github.com/a2aproject/a2a-go/issues/11)) ([2993b98](https://github.com/a2aproject/a2a-go/commit/2993b9830c072cfc6bc1feac81ad6695fc919a3a))
* handling artifacts and implementing send message stream ([#52](https://github.com/a2aproject/a2a-go/issues/52)) ([c3fa631](https://github.com/a2aproject/a2a-go/commit/c3fa6310a7b67d7f0771e688bbbd00730950ddb6))
* implement an a2aclient.Factory ([#50](https://github.com/a2aproject/a2a-go/issues/50)) ([49deee7](https://github.com/a2aproject/a2a-go/commit/49deee794474104bb7ebaf281895e6dd47d03f0c))
* implementing grpc server wrapper ([#37](https://github.com/a2aproject/a2a-go/issues/37)) ([071e952](https://github.com/a2aproject/a2a-go/commit/071e9522534e7aeaf0375451a73dc0b175e516b4))
* implementing message-message interaction ([#34](https://github.com/a2aproject/a2a-go/issues/34)) ([b568979](https://github.com/a2aproject/a2a-go/commit/b5689797dc63c25c2e8165830dc5f556ce784ad3))
* implementing task pushes ([#86](https://github.com/a2aproject/a2a-go/issues/86)) ([c210240](https://github.com/a2aproject/a2a-go/commit/c210240cc39787c6a66b508d4a5cb976612d5c5a))
* input-required and auth-required handling ([#70](https://github.com/a2aproject/a2a-go/issues/70)) ([3ac89ba](https://github.com/a2aproject/a2a-go/commit/3ac89ba98318964a960be7ae6b2be07909e7ac75))
* jsonrpc server ([#91](https://github.com/a2aproject/a2a-go/issues/91)) ([5491030](https://github.com/a2aproject/a2a-go/commit/549103074cdcf8f3a12cdd1f0bcbbc3a599dd0f1))
* logger ([#56](https://github.com/a2aproject/a2a-go/issues/56)) ([86ab9d2](https://github.com/a2aproject/a2a-go/commit/86ab9d2e8e41b27fd605c4025f04ffe1fcdcd368))
* request context loading ([#60](https://github.com/a2aproject/a2a-go/issues/60)) ([ab7a29b](https://github.com/a2aproject/a2a-go/commit/ab7a29b1ff309361fcb240f9fb0d4eb00c022c53))
* result aggregation part 1 - task store ([#38](https://github.com/a2aproject/a2a-go/issues/38)) ([d3c02f5](https://github.com/a2aproject/a2a-go/commit/d3c02f578ce72ce0ba2bf15299afc07d88f75594))
* result aggregation part 3 - concurrent task executor ([#40](https://github.com/a2aproject/a2a-go/issues/40)) ([265c3e7](https://github.com/a2aproject/a2a-go/commit/265c3e7f183aa79cbbd1d3cba02cdb24d43d80f5))
* result aggregation part 4 - integration ([#41](https://github.com/a2aproject/a2a-go/issues/41)) ([bab72d9](https://github.com/a2aproject/a2a-go/commit/bab72d9c72aa13614b2fac74925eb158c1daf91f))
* SDK type utilities ([#31](https://github.com/a2aproject/a2a-go/issues/31)) ([32b77b4](https://github.com/a2aproject/a2a-go/commit/32b77b492b838f0f6284ce63ed0558886c811781))
* server middleware API ([#63](https://github.com/a2aproject/a2a-go/issues/63)) ([738bf85](https://github.com/a2aproject/a2a-go/commit/738bf85565ebe190e163c87fb79d695254a4438b))
* server middleware integration ([#64](https://github.com/a2aproject/a2a-go/issues/64)) ([5dc8be0](https://github.com/a2aproject/a2a-go/commit/5dc8be03b20f96a684ce3703c14d6c6b5f9234ee))
* smarter a2aclient ([#88](https://github.com/a2aproject/a2a-go/issues/88)) ([322d05b](https://github.com/a2aproject/a2a-go/commit/322d05bc4fb73b4316adf88bbf3c42fb1e73379a))
* task event factory ([#95](https://github.com/a2aproject/a2a-go/issues/95)) ([fbf3bcf](https://github.com/a2aproject/a2a-go/commit/fbf3bcff0c4af7424733aeaf02a7b982c9b6e743)), closes [#84](https://github.com/a2aproject/a2a-go/issues/84)
* task executor docs ([#36](https://github.com/a2aproject/a2a-go/issues/36)) ([b6868df](https://github.com/a2aproject/a2a-go/commit/b6868df38d11f097e7a8d71bfec2d91ec9e7399e))
* task update logic ([0ac987f](https://github.com/a2aproject/a2a-go/commit/0ac987fcacd94d374ea9141ca917afa12814665f))


### Bug Fixes

* Execute() callers missing events ([#74](https://github.com/a2aproject/a2a-go/issues/74)) ([4c3389f](https://github.com/a2aproject/a2a-go/commit/4c3389f887cbcc0d402a5d20a7a7112d5890f64d))
* mark task failed when execution fails ([#94](https://github.com/a2aproject/a2a-go/issues/94)) ([ee0e7ed](https://github.com/a2aproject/a2a-go/commit/ee0e7ed693792782f4c3e0b3dc2361f03007a91f))
* push semantics update ([#93](https://github.com/a2aproject/a2a-go/issues/93)) ([76bff9f](https://github.com/a2aproject/a2a-go/commit/76bff9f8fadd4d2d9611c872d07d4efc626bafaf))
* race detector queue closed access ([c07b7d0](https://github.com/a2aproject/a2a-go/commit/c07b7d0014056a6b499d0363a13a3efc7b03519b))
* regenerate proto and update converters ([#81](https://github.com/a2aproject/a2a-go/issues/81)) ([c732060](https://github.com/a2aproject/a2a-go/commit/c732060cb007a661a059fe51b9a3907fb1790af5))
* streaming ([#92](https://github.com/a2aproject/a2a-go/issues/92)) ([ca7a64b](https://github.com/a2aproject/a2a-go/commit/ca7a64bd7b6d056b40b56b6ba14b38ef2eea8f8a))


### Miscellaneous Chores

* release 0.3.0 ([fa7cfba](https://github.com/a2aproject/a2a-go/commit/fa7cfbad3bbcf9fefe91a7fb769ee34f074a700a))

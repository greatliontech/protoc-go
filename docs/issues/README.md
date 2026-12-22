# Issue docs - deferred follow-ups

Tracked deferrals carrying an explicit `Lands` trigger. On resolution, durable rationale is promoted to package documentation or governing specifications and the resolved issue document is deleted.

| slug | summary | Lands |
|------|---------|-------|
| [descriptor-and-compile-structural-consolidation](descriptor-and-compile-structural-consolidation.md) | Unify five import-closure traversals in `descriptor` and deduplicate structural validation, extension lookup, PascalCase conversion, and reserved-span emission helpers across `descriptor` and `compile` so `anneal check ./descriptor ./compile` reports zero findings | Defer until triggered by user (user-authorized deferral) |
| [plugin-and-workspace-structural-consolidation](plugin-and-workspace-structural-consolidation.md) | Unify parallel request builders in `plugin` and deduplicate import-closure traversals and reserved-range loops in `workspace` so `anneal check ./plugin ./workspace` reports zero findings | Defer until triggered by user (user-authorized deferral) |

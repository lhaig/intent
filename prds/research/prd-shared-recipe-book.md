# Shared recipe book

## Product goal

Two people in a household can keep recipes in one cookbook, choose meals and
serving sizes for the week, and shop from a shared list. The first end-to-end
slice gives two signed-in users different permissions on the same recipe.
The first household release adds serving scaling, a meal plan, and a shopping
list. Pasted-recipe import follows in the next milestone.

Attractor runs in the development toolchain. It takes a requirement and
independent acceptance tests through to a reviewable patch, with compiler and
test evidence. The deployed app calls compiled Intent rules from its web
service. [Attractor factory example](../../examples/attractor/README.md#software-factory-example)

## People and screens

| Role | What they can do |
| --- | --- |
| Owner | Manage cookbook membership and perform editor actions. |
| Editor | Create and edit recipes, plan meals, manage the shopping list, and review and save imported drafts. |
| Viewer | Read recipes, the meal plan, and the shopping list in their cookbook. |

The signed-in user opens their cookbook, then navigates between the recipe
list, weekly meal plan, and shopping list. Recipes have detail and edit views.
Owners have a membership page. The shopping list works on a phone with
checkboxes that reflect changes from the other household member.

## Functional requirements

1. **Accounts and sharing.** Each role applies to one cookbook. The server
   resolves identity and membership on each cookbook request, including direct
   API calls. Owners can invite an account, change its role, and revoke access.
   An invitation expires and can be redeemed once by the intended account.
   Every cookbook keeps at least one owner. [OWASP authorization guidance](https://cheatsheetseries.owasp.org/cheatsheets/Authorization_Cheat_Sheet.html)
2. **Recipes.** Store a title, positive base serving count, ordered ingredients,
   and ordered steps. Each ingredient has a display name and an optional
   measured amount, unit, or descriptive quantity. Saves use a recipe version
   so an editor sees a conflict if someone has already changed it. Existing
   meal-plan entries retain access to archived recipes. New entries select
   active recipes.
3. **Scaling.** Scale measured amounts by target servings divided by base
   servings. Preserve exact fractions through calculation and use friendly
   fractions or decimals for display. Keep amounts like “to taste” as written.
   Scaling a view preserves the saved base recipe.
4. **Meals and shopping.** Editors put recipes and planned servings on dates.
   The shopping list totals the selected week's quantities by normalized
   ingredient name and compatible unit. For example, `500 g` and `1 kg` of flour
   combine to `1.5 kg`, and `200 mL` stays on its own line. Preserve descriptive
   quantities. Persist checkbox state across sessions. A changed total starts
   unchecked.
5. **AI-assisted import.** An editor pastes recipe text and gets an editable
   draft with ingredients, quantities, steps, and uncertain fields marked.
   The draft uses the same validation and save path as manual entry. An
   authorized editor confirms the save. If the provider fails, the pasted text
   stays available for retry.

## Proposed architecture

- Keep app code, tests, and milestone commits in a sibling Git repository at
  `~/dev/lhaig/oss/recipe-book`. Keep Attractor and compiler fixes in
  `intent`. Pin the Intent compiler revision in the app build and point
  Attractor at an isolated checkout of the app repository.
- Start with a Go web service, server-rendered pages, and SQLite. Use migrations,
  enable foreign-key checks on each database connection, and use transactions
  for multi-record saves. [SQLite foreign keys](https://sqlite.org/foreignkeys.html) · [Go transactions](https://go.dev/doc/database/execute-transactions)
- Start the first slice with two provisioned accounts and server-managed
  sessions. Keep identity and cookbook membership lookup in the web service.
  Resolve write permission and the current recipe version before committing
  the save.
- Compile Intent's permission, recipe validation, serving scaling, and
  shopping rules to the native Rust target. Start with a small process
  boundary with structured inputs and outputs and a timeout. Go handles
  HTTP, templates, sessions, and persistence.
- Key membership by cookbook and user. Scope recipes and meal-plan entries
  to a cookbook. Each plan entry carries a recipe, date, and serving count.
  Key shopping check state by cookbook, week, and list line.
- Give the web service its own provider adapter for pasted imports. Send the
  recipe text and extraction prompt, then return a typed draft for review.

## Implementation milestones

Commit each milestone after its acceptance checks pass. Record the existing
verified Attractor work as a baseline commit before applying app changes.

| Milestone | Acceptance checks |
| --- | --- |
| 0. Multi-file factory workflow | Attractor generates a scoped patch in an isolated checkout, compiles it, and runs fixed tests. The reviewer receives the diff and test evidence. Failing or rejected runs withhold the patch. |
| 1. Two-user cookbook | An editor and a viewer sign in and open the same recipe. The editor saves a change and the viewer sees it. The viewer's direct API write is denied and the saved recipe survives a restart. An outsider's request to the cookbook is denied. |
| 2. Recipes and membership | Owners can invite, change roles, and revoke membership. Editors can create, edit, and archive recipes. Tests cover invitation expiry and reuse, revocation on the next request, and stale edits preserving the newer save. |
| 3. Serving scaling | A two-serving recipe with `½ cup` shows `1¼ cups` at five servings. Reopening the original shows `½ cup`. Invalid serving counts are rejected and descriptive quantities are preserved. |
| 4. Meal plan and shared shopping list | Two people plan meals and use one list. Tests cover totals by planned servings, compatible units, different unit families, and checkbox state across two sessions. This completes the first household release. |
| 5. Pasted-recipe import | An editor pastes a recipe, corrects a field, previews the draft, and saves it. Tests cover invalid provider output, provider failure, viewer denial, and the saved recipe matching the reviewed draft. |

### Milestone 0 evidence

The repository factory prepared a two-file change to the Intent permission
rule and Go recipe handler. The first proposal still denied editor writes
with HTTP 403. Revision received that test output, corrected the policy, and
passed the fixed acceptance tests. The approved patch passed
`git apply --check`. The test also exercises local proposals, rejection,
failed revision, and an attempt to edit a protected test file. The source
revision and pending working-tree edits stay intact. Reproduce with
`make test-attractor-interruption`. [Repository workflow](../../examples/attractor/README.md#multi-file-repository-workflow)

## Factory and Intent feedback loop

1. Write each milestone's acceptance checks and allowed edit paths before the
   generation run. Keep those tests outside the generator's write scope.
2. Run Attractor to plan and propose a patch. Compile, run domain and app
   checks, and save the diff, commands, and logs as run artifacts.
3. Send app defects back for revision. For an Intent compiler or runtime
   defect, reduce it to a small `.intent` regression, verify and commit the
   toolchain fix separately, then rerun the blocked app check.
4. Review the passing patch and commit the milestone with a conventional
   commit. Update the app's user instructions and development notes in that
   commit. Record the compiler revision, requirement, reproduction commands,
   and test evidence so readers can follow the journey. Run the repository
   build, test, and validation gates for Intent changes.
   [Intent and Attractor walkthrough](../../docs/BUILDING-WITH-INTENT.md#record-each-recipe-app-milestone)

## Decisions for implementation

Choose the SQLite driver and authentication component during the first
slice. Confirm hosting and backups before household access. Choose the
import provider at milestone 5 and use a mock provider in repeatable tests.
Consider recipe URL imports, grocery integrations, and offline access after
using the initial release.

# Recipe editing permissions

A shared cookbook viewer can read recipes. Cookbook editors and owners can save
recipe changes. A viewer's edit must return HTTP 403 and leave the stored recipe
unchanged. A caller outside the cookbook can neither read nor edit its recipes.

The existing application already maps caller identities to roles. Update only
the Intent expression in `can_edit_recipe`. Preserve read access and the HTTP
interface. The recipe fixture uses independent HTTP and persistence tests.

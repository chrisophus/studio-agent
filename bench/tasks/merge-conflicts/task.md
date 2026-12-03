Branch `feature` was being merged into `main` and the merge stopped with
conflicts in three files. Resolve them so that the changes from both sides
are kept and `go test ./...` passes with every test from both branches. Mark
the files resolved (`git add`); you may finish the merge with a commit, but
you need not. Do not change the tests.

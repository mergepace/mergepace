---
week: 2026-12-21
kind: Mergepace now
---
- **The rule "code comes with tests" no longer passes a language Mergepace doesn't know.** It knows how tests are named in six languages. In any other, such as Rust or Kotlin, it used to say "No code changed" and pass. Now a reviewer answers the rule on that commit, and the check says so. The rule's panel under **Knowledge › House rules** shows which it is in your repository. A change in those six languages gets the same answer as before. One with only other code in it, such as a script or a style sheet, goes to a reviewer too.

---
name: dev-cycle
description: Full development pipeline — plan, test, implement, review, verify, remember, improve — for a described feature/service given a task description and architecture notes.
allowed_tools: ["Read", "Write", "Edit", "Bash", "Grep", "Glob"]
argument-hint: "<task description> | <architecture notes>"
---

# /dev-cycle

Run the complete pipeline for a feature or service: **plan → test → implement → review → verify → remember → improve**.

## Inputs

Provide, as arguments or pasted below the command:

- **Task description** — what needs to be built and why.
- **Architecture notes** — key constraints, existing patterns, integration points.

## Phases

### 1. Plan

- Use `ecc:plan` (planner agent) to restate requirements, list risks/dependencies, and produce a step-by-step plan.
- **Wait for explicit user CONFIRM** before touching any code.

### 2. Test (RED)

- Use `ecc:tdd-guide` / `/tdd` to write failing tests first for the smallest slice of the plan.
- Run the tests and confirm they fail for the right reason.

### 3. Implement (GREEN)

- Write the minimal implementation to make the tests pass.
- No speculative abstractions — smallest coherent change (YAGNI/KISS per project coding-style rules).
- Refactor once green, keeping tests passing.

### 4. Review

- Use `ecc:code-review` for general quality/security review of the diff.
- If the change touches auth, input handling, DB queries, or external APIs, additionally invoke `security-reviewer`.
- Address CRITICAL and HIGH findings before continuing.

### 5. Verify

- Run the project's test suite and relevant checks (e.g. `node tests/run-all.js`, lint).
- Use `ecc:checkpoint` to confirm the change matches the plan and meets the 80%+ coverage bar.
- Confirm no regressions in adjacent functionality.

### 6. Remember

- Use `ecc:learn` (or `ecc:learn-eval`) to extract any reusable pattern, decision, or gotcha from this cycle and save it as a skill/memory for future work.
- Only save what is non-obvious — skip anything already derivable from the code.

### 7. Improve

- Use `ecc:code-simplifier` or `refactor-clean` for a final behavior-preserving pass: remove dead code, simplify, tighten naming.
- Re-run verification after any change from this pass.

## Stop Conditions

- If architecture notes conflict with existing code, stop and ask — do not invent a compromise.
- Do not skip phases; do not commit without an explicit user request (see git-workflow rules).

## Output

- One-paragraph summary of what was built, what was verified, and what (if anything) was saved to memory.

## Notes

- Treat this as a scaffold, not a hard-coded script — adapt phase depth to the size of the task.
- Update this command if the pipeline evolves materially.
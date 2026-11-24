# Design

How Lanvoy is meant to work, and why: its base concepts, its architecture and its features. Documentation for the people who use Lanvoy will live in `docs/`, once there is a product to use.

## Reading order

From the big picture to the detail:

1. **[Overview](overview.md):** Lanvoy on one page.
2. **Concepts** and **architecture:** how Lanvoy works underneath.
3. **Features:** what each feature does, in detail.

## Contents

| Path              | Holds                                                      | Lifetime                |
| ----------------- | ---------------------------------------------------------- | ----------------------- |
| `overview.md`     | The problem, the layers, the properties, the borders       | Permanent               |
| `concepts/`       | The ideas every feature relies on, and a glossary          | Permanent               |
| `architecture.md` | Components, connectors, observation, data, requirements    | Permanent               |
| `features/`       | One document per feature the concepts do not already cover | Until the feature ships |

A file or folder is added with its first written document; there are no empty placeholders.

When a feature ships, its document is divided and then removed:

- What users need, such as its behavior, options and limits, moves to `docs/`.
- What applies to several features moves to `concepts/`.
- The code and its tests hold the build details; the git history keeps the reasons.

## Rules

- A choice is stated with its reason and the main alternative rejected. Earlier reasoning stays in the git history, in each pull request's **Why**.
- A document states only what is decided. Each open question is a GitHub issue labeled `design`; where a sentence depends on one, it says so on the spot, with a link to the issue.
- A term enters the glossary when a document first uses it.
- Progress is tracked in GitHub issues and milestones, not in these documents.

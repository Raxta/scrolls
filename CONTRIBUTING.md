# Contributing to Scrolls

[Русский](CONTRIBUTING.ru.md) · [Quick start](docs/first-run.md) · [MIT license](LICENSE)

You can write in English or Russian. If you suspect a vulnerability, [report it privately](SECURITY.md). Keep the details out of public issues and pull requests.

## Report a bug or suggest a change

Search [open and closed issues](https://github.com/Raxta/scrolls/issues?q=is%3Aissue). If you cannot find a match, [choose a template](https://github.com/Raxta/scrolls/issues/new/choose).

- For a bug, include the output of `scrolls --version` and your operating system and version. Give the fewest steps to reproduce the bug with test data. Describe what you expected and what happened.
- For a suggestion, describe your task, the steps you take today and the result you need. Explain how to check the change.

Remove tokens, project data and personal paths from text, logs, screenshots and attachments. Use a separate directory with fictional data.

## Submit a pull request

1. Fork the repository on GitHub and create a branch from `main`. Keep the changes focused on one task.
2. Add or update tests for changes in behavior. When you edit a guide, update both the English original (`*.md`) and the Russian translation (`*.ru.md`). Keep the links between them. Format the Go files you changed with `gofmt`.
3. Run these commands from the root of a clean checkout with Go, Node.js and npm installed. The commit linking tests need Git 2.45 or later for `--no-lazy-fetch`. Build the interface first. Go embeds the files from `web/dist` in the server.

   ```sh
   git --no-lazy-fetch --version
   npm --prefix web ci
   node web/check-docs.mjs
   npm --prefix web run build
   npm --prefix web test
   go test ./...
   ```

4. Open a pull request against `main`. Link the issue if one exists. Describe the change and how to check it. List the results and any checks you could not run. Review the changes and attachments for confidential data.

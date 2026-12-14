# Variables an application's code reads

Before an application's first build, and on its Environment tab afterwards,
the control panel reads the repository (one archive download through the
GitHub App's read-only token) and lists the environment variables the code
uses that have no value yet.

- **Needed to start**: read with no fallback, for example `ENV.fetch("NAME")`
  in Ruby, `os.environ["NAME"]` in Python, or a bare `ENV["NAME"]` in a Rails
  YAML configuration file.
- **Generate**: offered for names that look like a key the application only
  needs to exist (`…_KEY`, `…_SECRET`, `…_SALT`, `SECRET_KEY_BASE`). It fills
  in 64 random hexadecimal characters in the form; nothing is saved until you
  save the form, and a variable that already has a value is never offered.
  Keys a provider issues (API keys, client secrets, access keys) are listed
  but have to be entered.
- **Rails master key**: when the repository has `config/credentials.yml.enc`,
  the key is tested against that file. In the new-application form the typed
  key is tested by the control panel; for an existing application the hosting
  agent tests its saved key and answers only "opens", "wrong" or "missing".
  A master key cannot be generated: only the key the file was encrypted with
  opens it. A `RAILS_MASTER_KEY` that is not 32 hexadecimal characters is
  refused when it is entered.

The scan is textual. It skips tests, dependencies, deploy-tool configuration
and development-only files, and it cannot see a variable whose name is built
at run time or what shape a value must have.

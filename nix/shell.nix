{
  perSystem = {
    go,
    pkgs,
    withGo,
    ...
  }: let
    # Oracle for the port: generates golden fixtures by running Composer's
    # own PHP from .ref/ (see docs/PORTING.md) and runs the e2e comparisons
    # against real Composer.
    php = pkgs.php84;
    composer = php.packages.composer; # only to install .ref/composer's dependencies

    ref-sync = pkgs.writeShellApplication {
      name = "ref-sync";
      runtimeInputs = [pkgs.git php composer];
      text = ''
        exec "$(git rev-parse --show-toplevel)/tools/upstream/ref-sync.sh"
      '';
    };
  in {
    devShells.default = pkgs.mkShell {
      packages =
        [go]
        ++ map withGo (with pkgs; [
          gopls # language server
          delve # debugger
          golangci-lint # linter behind `just lint`, config in .golangci.yml
          # what editor Go integrations (vscode-go, vim-go) install
          gotools
          go-tools
          gomodifytags
          impl
          gotests
          iferr
        ])
        ++ [
          pkgs.just # task runner
          php
          composer
          pkgs.unzip # what Composer extracts with; the archive tests compare against it
          ref-sync

          # Workflow
          pkgs.git
          pkgs.gh # GitHub CLI: releases, CI
        ];

      # Keep accidental cgo out (the race detector needs CGO_ENABLED=1 per
      # command), and keep the compiler the shell provides.
      CGO_ENABLED = "0";
      GOTOOLCHAIN = "local";
    };

    formatter = pkgs.alejandra;
  };
}

{
  description = "leangage: web services whose core is a kernel proved in Lean";
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    flake-parts.url = "github:hercules-ci/flake-parts";
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    leankeel = {
      url = "github:conao3/rust-leankeel";
      inputs.nixpkgs.follows = "nixpkgs";
      inputs.leanfran.follows = "leanfran";
    };
    leanfran = {
      url = "github:conao3/lean-leanfran";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };
  outputs =
    inputs:
    inputs.flake-parts.lib.mkFlake { inherit inputs; } {
      # leanfran and leankeel decide which of these systems have a dev shell and a package.
      systems =
        builtins.filter
          (system: inputs.leanfran.packages ? ${system} && inputs.leankeel.packages ? ${system})
          [
            "x86_64-linux"
            "aarch64-linux"
            "aarch64-darwin"
          ];
      imports = [ inputs.treefmt-nix.flakeModule ];
      perSystem =
        { pkgs, system, ... }:
        let
          leanfran = inputs.leanfran.packages.${system};
        in
        {
          treefmt = {
            projectRootFile = "flake.nix";
            programs.gofmt.enable = true;
            programs.nixfmt.enable = true;
            programs.rustfmt = {
              enable = true;
              edition = "2024";
            };
            programs.ruff-check.enable = true;
            programs.ruff-format.enable = true;
          };
          devShells.default = pkgs.mkShell {
            packages = [
              pkgs.cargo
              pkgs.cargo-deny
              pkgs.clippy
              pkgs.gcc
              pkgs.git
              pkgs.gnumake
              pkgs.go
              pkgs.govulncheck
              pkgs.lean4
              (pkgs.pip-audit.overridePythonAttrs (old: {
                pypaBuildFlags = (old.pypaBuildFlags or [ ]) ++ [ "--skip-dependency-check" ];
              }))
              pkgs.postgresql
              pkgs.pyright
              pkgs.python314
              pkgs.python313
              pkgs.rust-analyzer
              pkgs.rustc
              pkgs.rustfmt
              pkgs.uv
              (inputs.leankeel.packages.${system}.default.overrideAttrs { doCheck = false; })
              leanfran.leanfran
            ];
            UV_PYTHON_DOWNLOADS = "never";
            # pip-audit asks this Python for the version of its pip.
            PIPAPI_PYTHON_LOCATION = "${pkgs.python314.withPackages (ps: [ ps.pip ])}/bin/python3";
          };
          packages.default = pkgs.rustPlatform.buildRustPackage {
            pname = "leangage-calculator";
            version = "0.2.0";
            src = pkgs.lib.cleanSource ./.;
            cargoRoot = "samples/rust";
            buildAndTestSubdir = "samples/rust";
            cargoLock.lockFile = ./samples/rust/Cargo.lock;
            nativeBuildInputs = [
              pkgs.go
              pkgs.lean4
              leanfran.leanfran
            ];
            preBuild = ''
              make generate
            '';
            cargoBuildFlags = [
              "--package"
              "leangage-calculator"
              "--bin"
              "leangage-calculator"
            ];
            doCheck = false;
            meta = {
              mainProgram = "leangage-calculator";
              license = pkgs.lib.licenses.asl20;
            };
          };
        };
    };
}

{
  description = "Leangage: web services whose core is a kernel proved in Lean";
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    flake-parts.url = "github:hercules-ci/flake-parts";
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    leankeel = {
      url = "github:conao3/rust-leankeel/a5815bf6a1432902444e14514e26b9421ea0a1f0";
      inputs.nixpkgs.follows = "nixpkgs";
      inputs.leanfran.follows = "leanfran";
    };
    leanfran = {
      url = "github:conao3/lean-leanfran/420a7dce66dda3cbfd03b884d453cb8de63a0fc6";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };
  outputs =
    inputs:
    inputs.flake-parts.lib.mkFlake { inherit inputs; } {
      systems = [
        "x86_64-linux"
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
              pkgs.clippy
              pkgs.gcc
              pkgs.git
              pkgs.gnumake
              pkgs.go
              pkgs.lean4
              pkgs.postgresql
              pkgs.python314
              pkgs.rust-analyzer
              pkgs.rustc
              pkgs.rustfmt
              pkgs.uv
              inputs.leankeel.packages.${system}.default
              leanfran.leanfran
            ];
            UV_PYTHON_DOWNLOADS = "never";
          };
          packages.default = pkgs.rustPlatform.buildRustPackage {
            pname = "leangage-calculator";
            version = "0.1.2";
            src = ./.;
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

{
  description = "agent-run - Execute commands silently, showing output only on failure";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-25.11";
  };

  outputs = { self, nixpkgs }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
    in
    {
      packages.${system}.default = pkgs.buildGoModule {
        pname = "agent-run";
        version = "0.1.0";
        src = ./.;
        vendorHash = null; # no external dependencies

        nativeBuildInputs = [ pkgs.bash pkgs.gnumake ];

        buildPhase = ''
          make build
        '';

        installPhase = ''
          mkdir -p $out/bin
          cp agent-run $out/bin/
        '';

        doCheck = false;

        meta = {
          description = "Execute commands silently, showing output only on failure";
          platforms = [ "x86_64-linux" ];
        };
      };

      checks.${system}.default = pkgs.buildGoModule {
        pname = "agent-run";
        version = "0.1.0";
        src = ./.;
        vendorHash = null;

        nativeBuildInputs = [ pkgs.bash pkgs.gnumake ];

        buildPhase = ''
          make build
        '';

        checkPhase = ''
          make test
        '';

        installPhase = ''
          mkdir -p $out/bin
          cp agent-run $out/bin/
        '';

        doCheck = true;
      };
    };
}

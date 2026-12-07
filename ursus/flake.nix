{
  description = "ursus: GPU rig NixOS config (llama.cpp + super-badger)";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs?ref=nixos-26.05";
    super-badger = {
      url = "github:canavan-a/super-badger";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs = { self, nixpkgs, super-badger, ... }:
    {
      nixosConfigurations.ursus = nixpkgs.lib.nixosSystem {
        system = "x86_64-linux";
        modules = [
          ./hardware-configuration.nix
          ./configuration.nix
          super-badger.nixosModules.default
        ];
      };
    };
}

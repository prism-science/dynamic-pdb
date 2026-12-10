"""Synthetic model and structure-factor files for the mmtbx scripts' tests.

A small helix of ALA residues (N, CA, C, O; optional riding hydrogens) in a P 21 21 21 cell, and
structure factors computed from it: amplitudes or intensities with sigmas and wwPDB's
_refln.status free set, in one or more data blocks, labelled the way wwPDB SF files are. The data
are the model's own Fcalc, so the model's CC_mask against them is close to 1. A block can hold
several column sets (COLUMN_SETS), as wwPDB files with merged and anomalous data do.

altloc_atoms gives the same helix with SER side chains in two conformers (altlocs A and B) at
ALTLOC_RESIDUES, each conformer at the occupancy asked for. Data computed from it use those
occupancies, so a model with other occupancies is off the data.

Run as a program it writes one model and its data, for the job's integration test, and with
--ensemble also a two-member Ensemble of the helix (ENSEMBLE_SHIFT apart, each at occupancy 0.5, as
ensemble refinement writes its members), scored against the same data:
  python synthetic.py --model model.cif --data structure_factors.cif [--ensemble ensemble.cif]
"""
from __future__ import absolute_import, division, print_function

import argparse
import collections
import math

CELL = (30.0, 32.0, 44.0, 90.0, 90.0, 90.0)
SPACE_GROUP = "P 21 21 21"
RESIDUES = 12
# Each residue's atoms: name, element, radius from the helix axis (A), turn offset (degrees),
# rise offset (A).
BACKBONE = (("N", "N", 1.6, 0.0, 0.0), ("CA", "C", 2.3, 28.0, 0.5),
            ("C", "C", 1.7, 62.0, 1.0), ("O", "O", 2.9, 74.0, 1.3))
TURN_PER_RESIDUE = 100.0
RISE_PER_RESIDUE = 1.5
CENTRE = (15.0, 16.0, 13.0)
B_FACTOR = 18.0

# Residues that altloc_atoms makes SER with two side-chain conformers. The backbone stays one
# conformer (blank altloc); CB and OG are in altloc A and in altloc B.
ALTLOC_RESIDUES = (3, 6, 9)
# Each conformer's side-chain atoms, as in BACKBONE. Conformer A points up the helix axis and B
# down, so their OG atoms are 3.2 A apart.
SIDE_CHAINS = {
  "A": (("CB", "C", 3.7, 28.0, 1.0), ("OG", "O", 4.6, 28.0, 2.1)),
  "B": (("CB", "C", 3.7, 28.0, 0.0), ("OG", "O", 4.6, 28.0, -1.1)),
}
# The conformers' occupancies in the altloc data.
TRUE_OCCUPANCIES = (("A", 0.7), ("B", 0.3))

# How far the second member of the --ensemble model sits from the first, in x, y and z (A).
ENSEMBLE_SHIFT = (0.4, 0.3, -0.2)

# One atom. occupancy None means the member's occupancy (pdb_text's occupancy argument).
Atom = collections.namedtuple(
  "Atom", "residue name element x y z resname altloc occupancy", defaults=("ALA", "", None))


def helix_position(residue, radius, turn, rise, shift=(0.0, 0.0, 0.0)):
  """x, y, z of a point of residue (counted from 1) at radius, turn and rise offsets."""
  angle = math.radians((residue - 1) * TURN_PER_RESIDUE + turn)
  return (CENTRE[0] + radius * math.cos(angle) + shift[0],
          CENTRE[1] + radius * math.sin(angle) + shift[1],
          CENTRE[2] + (residue - 1) * RISE_PER_RESIDUE + rise + shift[2])


def helix_atoms(shift=(0.0, 0.0, 0.0), hydrogens=False):
  """The helix's atoms, residue by residue."""
  atoms = []
  for residue in range(1, RESIDUES + 1):
    for name, element, radius, turn, rise in BACKBONE:
      x, y, z = helix_position(residue, radius, turn, rise, shift)
      atoms.append(Atom(residue, name, element, x, y, z))
      if hydrogens and name == "CA":
        atoms.append(Atom(residue, "HA", "H", x + 0.6, y + 0.6, z + 0.5))
  return atoms


def altloc_atoms(occupancies):
  """The helix with SER at ALTLOC_RESIDUES: the backbone once, then CB and OG for each
  (altloc, occupancy) in occupancies, in that order. (("A", 1.0),) gives conformer A alone."""
  # A residue's side chains follow its last backbone atom (O), so its atoms stay together.
  last_backbone_atom = BACKBONE[-1][0]
  atoms = []
  for atom in helix_atoms():
    if atom.residue not in ALTLOC_RESIDUES:
      atoms.append(atom)
      continue
    atoms.append(atom._replace(resname="SER"))
    if atom.name == last_backbone_atom:
      for altloc, occupancy in occupancies:
        for name, element, radius, turn, rise in SIDE_CHAINS[altloc]:
          x, y, z = helix_position(atom.residue, radius, turn, rise)
          atoms.append(Atom(atom.residue, name, element, x, y, z, "SER", altloc, occupancy))
  return atoms


def pdb_text(members, occupancy=1.0):
  """PDB-format text of one or more members (lists of Atom), with the cell. Atoms without their
  own occupancy get occupancy."""
  lines = ["CRYST1%9.3f%9.3f%9.3f%7.2f%7.2f%7.2f %-11s" % (CELL + (SPACE_GROUP,))]
  serial = 0
  for index, atoms in enumerate(members):
    if len(members) > 1:
      lines.append("MODEL     %4d" % (index + 1))
    for atom in atoms:
      serial += 1
      lines.append("ATOM  %5d %-4s%1s%3s A%4d    %8.3f%8.3f%8.3f%6.2f%6.2f          %2s"
                   % (serial, " " + atom.name if len(atom.name) < 4 else atom.name, atom.altloc,
                      atom.resname, atom.residue, atom.x, atom.y, atom.z,
                      occupancy if atom.occupancy is None else atom.occupancy, B_FACTOR,
                      atom.element))
    if len(members) > 1:
      lines.append("ENDMDL")
  lines.append("END")
  return "\n".join(lines) + "\n"


def model_cif(members, occupancy=1.0):
  """mmCIF text of one or more members, as wwPDB model files are."""
  import iotbx.pdb
  pdb_input = iotbx.pdb.input(source_info=None, lines=pdb_text(members, occupancy))
  hierarchy = pdb_input.construct_hierarchy()
  return hierarchy.as_mmcif_string(crystal_symmetry=pdb_input.crystal_symmetry())


def calculated_amplitudes(members, d_min):
  """|Fcalc| of the members' atoms together, each member at 1/len(members) occupancy (an atom
  with its own occupancy, as altloc_atoms gives, keeps it)."""
  import iotbx.pdb
  pdb_input = iotbx.pdb.input(source_info=None, lines=pdb_text(members, 1.0 / len(members)))
  structure = pdb_input.xray_structure_simple()
  return abs(structure.structure_factors(d_min=d_min).f_calc())


def sigma(value):
  return 0.02 * value + 0.1


def anomalous_pair(value, centric):
  """value and its sigma for both Bijvoet mates; wwPDB writes no minus mate for a centric
  reflection."""
  if centric:
    return (value, sigma(value), None, None)
  return (value, sigma(value), value, sigma(value))


# The column sets a structure-factor block can hold, by name: wwPDB's columns, and their values
# from a reflection's |Fcalc| and whether it is centric (None where wwPDB writes "?"). The data
# have no anomalous signal: both Bijvoet mates are |Fcalc|.
COLUMN_SETS = {
  "amplitudes": (("_refln.F_meas_au", "_refln.F_meas_sigma_au"),
                 lambda f, centric: (f, sigma(f))),
  "intensities": (("_refln.intensity_meas", "_refln.intensity_sigma"),
                  lambda f, centric: (f * f, sigma(f * f))),
  # Merged intensities in the older F-squared columns, which cctbx reads as intensities too.
  "squared_amplitudes": (("_refln.F_squared_meas", "_refln.F_squared_sigma"),
                         lambda f, centric: (f * f, sigma(f * f))),
  "anomalous_amplitudes": (("_refln.pdbx_F_plus", "_refln.pdbx_F_plus_sigma",
                            "_refln.pdbx_F_minus", "_refln.pdbx_F_minus_sigma"),
                           lambda f, centric: anomalous_pair(f, centric)),
  "anomalous_intensities": (("_refln.pdbx_I_plus", "_refln.pdbx_I_plus_sigma",
                             "_refln.pdbx_I_minus", "_refln.pdbx_I_minus_sigma"),
                            lambda f, centric: anomalous_pair(f * f, centric)),
  # Not observations, but mmtbx scores them as a merged amplitude array (6ONG has them).
  "anomalous_differences": (("_refln.pdbx_anom_difference", "_refln.pdbx_anom_difference_sigma"),
                            lambda f, centric: (0.05 * f, sigma(0.05 * f))),
}


def refln_block(name, members, d_min, kind):
  """One wwPDB-style structure-factor data block with the column set kind, or with each column
  set of kind, in that order, when it is a tuple."""
  amplitudes = calculated_amplitudes(members, d_min)
  flags = amplitudes.generate_r_free_flags(fraction=0.1, max_free=None)
  centric = amplitudes.centric_flags().data()
  kinds = (kind,) if isinstance(kind, str) else tuple(kind)
  for each in kinds:
    if each not in COLUMN_SETS:
      raise ValueError("unknown data kind %r" % each)
  columns = [column for each in kinds for column in COLUMN_SETS[each][0]]
  cell = CELL
  lines = [
    "data_%s" % name,
    "_cell.length_a %.3f" % cell[0], "_cell.length_b %.3f" % cell[1], "_cell.length_c %.3f" % cell[2],
    "_cell.angle_alpha %.2f" % cell[3], "_cell.angle_beta %.2f" % cell[4], "_cell.angle_gamma %.2f" % cell[5],
    "_symmetry.space_group_name_H-M '%s'" % SPACE_GROUP,
    "loop_",
    "_refln.crystal_id", "_refln.wavelength_id", "_refln.scale_group_code",
    "_refln.index_h", "_refln.index_k", "_refln.index_l",
    "_refln.status",
  ] + columns
  for index, f, free, is_centric in zip(amplitudes.indices(), amplitudes.data(), flags.data(), centric):
    values = [value for each in kinds for value in COLUMN_SETS[each][1](f, is_centric)]
    lines.append("1 1 1 %d %d %d %s %s" % (
      index[0], index[1], index[2], "f" if free else "o",
      " ".join("?" if value is None else "%.4f" % value for value in values)))
  return "\n".join(lines) + "\n"


def structure_factors_cif(blocks, d_min=2.0, kind="amplitudes"):
  """Structure-factor text with one block per (name, members) in blocks, in that order. kind is a
  name in COLUMN_SETS, or a tuple of them."""
  return "".join(refln_block(name, members, d_min, kind) for name, members in blocks)


def main():
  parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
  parser.add_argument("--model", required=True, help="where to write the model (mmCIF)")
  parser.add_argument("--data", required=True, help="where to write its structure factors (mmCIF)")
  parser.add_argument("--ensemble", help="where to also write a two-member Ensemble of the helix (mmCIF)")
  args = parser.parse_args()
  members = [helix_atoms()]
  with open(args.model, "w") as model:
    model.write(model_cif(members))
  with open(args.data, "w") as data:
    data.write(structure_factors_cif([("r0testsf", members)]))
  if args.ensemble:
    with open(args.ensemble, "w") as ensemble:
      ensemble.write(model_cif([helix_atoms(), helix_atoms(shift=ENSEMBLE_SHIFT)], occupancy=0.5))


if __name__ == "__main__":
  main()

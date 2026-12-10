"""Whole-model RSCC (CC_mask) of one model against its entry's structure factors.

CC_mask (Afonine et al. 2018, https://doi.org/10.1107/S2059798318009324) is the correlation,
over the grid points inside the model's mask, of two maps:
  - the model's 2mFo-DFc map: map coefficients from the model's own Fmodel (its coordinates,
    the measured data, bulk solvent and scaling), so the phases are the model's own; missing
    reflections filled with DFc and the map isotropized, as mmtbx.real_space_correlation does
    by default for this map;
  - the model's Fc map: structure factors of the model's atoms at the data's resolution.

Atoms: every non-hydrogen atom, waters and ligands included. Alternate conformers (altlocs) are
all scored, each atom weighted by its own occupancy: the X-ray structure keeps every conformer's
atoms with their occupancies, so Fmodel (and with it the map's phases) and the Fc map weight each
conformer by its occupancy, and the CC mask covers every conformer's atoms. An atom at zero
occupancy adds nothing to Fmodel or the Fc map (mmtbx's bulk-solvent mask leaves it out too) but
is inside the CC mask and counted in parameters.atoms.

An Ensemble (a file with several MODEL records) is scored as one model: mmtbx's ensemble Fmodel
(mmtbx.utils.fmodel_simple with one structure per member) sums the members' Fcalc and averages
their bulk-solvent masks; the Fc map and the mask cover every member's atoms.

Data: the first data block's measured amplitudes or intensities (intensities through
French-Wilson), with anomalous pairs merged, chosen by mmtbx's own scores. Anomalous differences
and calculated amplitudes, which cctbx also reads as amplitudes, are never offered. The scores
ignore whether an array is merged or anomalous, so a file with both of one kind (3GAH: F_meas_au
and pdbx_F_plus/minus) ties and mmtbx will not choose. Of the tied arrays the script then uses the
merged one, the depositor's own merging; if several merged arrays are tied, the one in wwPDB's
standard column for its kind (F_meas_au, intensity_meas). parameters.data.labels names the array
used.

Per residue, from the same 2mFo-DFc map: mmtbx.maps.correlation.from_map_map_atoms, the
correlation of that map with the Fc map over the grid points within wwPDB's (EDS) atom radius of
the residue's atoms. A residue is one residue group (author chain, residue number, insertion
code) with all of its altloc conformers, so it has one value. In an Ensemble the residue's atoms
of every member are scored together against the Fc map of every member's atoms (the pooled
value, under "residues"); "per_member" adds each member's own value: its atoms, its own Fc map
with its occupancies rescaled to 1.0 (member_at_full_occupancy), against the same 2mFo-DFc map.

Prints one JSON object on stdout. Exit code 0 means the JSON says what happened: "ok" with a
value, or "no_value" with a reason that a rerun cannot change. Exit code 3 means the run hit
--memory-limit-mb. Any other exit is a failure.

--version prints only the "software" and "script" parts, so the job can check the image's cctbx
version before it reads any file.
"""
from __future__ import absolute_import, division, print_function

import argparse
import collections
import contextlib
import hashlib
import json
import os
import resource
import sys
import time

SCRIPT_NAME = "model_rscc.py"
SCRIPT_VERSION = "3"

EXIT_MEMORY_LIMIT = 3

# Settings recorded in every result. Changing one changes what the value means: bump
# SCRIPT_VERSION with it.
MAP_TYPE = "2mFo-DFc"
GRID_RESOLUTION_FACTOR = 0.25
SCATTERING_TABLE = "n_gaussian"
# mmtbx.real_space_correlation's defaults for its 2mFo-DFc map (map_2).
FILL_MISSING_REFLECTIONS = True
ISOTROPIZE_MAP = True
# Which atoms the value covers, recorded as parameters.atoms.rule.
ATOM_RULE = ("every non-hydrogen atom of every altloc conformer, each weighted by its own occupancy"
             " in Fmodel and the Fc map; the CC mask covers all of them")
# How the per-residue values are computed, recorded as parameters.per_residue.
PER_RESIDUE_METHOD = "mmtbx.maps.correlation.from_map_map_atoms"
PER_RESIDUE_MAP = "the 2mFo-DFc map of the whole-model value"
PER_RESIDUE_MODEL_DENSITY = ("Fc of the model's atoms (every member's) at the data's d_min, on the"
                             " same grid, sigma-scaled")
PER_RESIDUE_RESIDUE = ("one residue group per author chain, residue number and insertion code, with"
                       " every altloc conformer's atoms at their own occupancies")
PER_RESIDUE_MASK = ("grid points within radius_angstrom of any of the residue's atoms; the radius is"
                    " wwPDB's (EDS) rule from d_min: 0.7 below 0.6 A, 0.7 + (d_min - 0.6)/3 up to"
                    " 3.0 A, d_min/2 above")
PER_RESIDUE_POOLING = ("the residue's atoms of every member, against the Fc map of every member's"
                       " atoms")
PER_MEMBER_OCCUPANCY = ("each member's occupancies divided by the highest occupancy of its atoms"
                        " without an altloc (of all its atoms if it has none), so those atoms sit at"
                        " 1.0 and altloc conformers keep their ratios")
PER_MEMBER_MODEL_DENSITY = "Fc of the member's own atoms at the data's d_min, on the same grid, sigma-scaled"
PER_MEMBER_MASK = "the per-residue radius around the member's atoms of the residue"

# Reasons for "no_value". The Go job lists the same set.
REASON_NO_ATOMS = "no_atoms"
REASON_NO_CRYSTAL_SYMMETRY = "no_crystal_symmetry"
REASON_SYMMETRY_MISMATCH = "symmetry_mismatch"
REASON_NO_DATA_BLOCK = "no_data_block"
REASON_NO_USABLE_DATA = "no_usable_data"
REASON_UNKNOWN_SCATTERING_TYPE = "unknown_scattering_type"
REASON_MODEL_FILE_UNREADABLE = "model_file_unreadable"
REASON_DATA_FILE_UNREADABLE = "data_file_unreadable"

ENSEMBLE_MODE_MEMBERS = "members"
ENSEMBLE_MODE_SINGLE_STRUCTURE = "single_structure"


class NoValue(Exception):
  """The inputs cannot give a value; a rerun on the same files gives the same answer."""

  def __init__(self, reason, detail):
    Exception.__init__(self, "%s: %s" % (reason, detail))
    self.reason = reason
    self.detail = detail


def log(message):
  print(message, file=sys.stderr)
  sys.stderr.flush()


def file_sha256(path):
  digest = hashlib.sha256()
  with open(path, "rb") as handle:
    for chunk in iter(lambda: handle.read(1 << 20), b""):
      digest.update(chunk)
  return digest.hexdigest()


def cctbx_version():
  """The installed cctbx release. Without fail_with_none, a missing version file would give a
  made-up date-based version instead of an error."""
  from libtbx.version import get_version
  version = get_version(fail_with_none=True)
  if version is None:
    raise RuntimeError("the cctbx installation records no version")
  return version


def identity():
  return {
    "software": {"name": "cctbx", "version": cctbx_version()},
    "script": {"name": SCRIPT_NAME, "version": SCRIPT_VERSION, "sha256": file_sha256(__file__)},
  }


@contextlib.contextmanager
def reading(reason):
  """Turns an error while an input file is read into NoValue(reason): iotbx raises Sorry and
  ValueError subclasses for bad files. MemoryError is the --memory-limit-mb cap, not a bad file:
  it goes on to main, which exits with EXIT_MEMORY_LIMIT."""
  try:
    yield
  except MemoryError:
    raise
  except Exception as error:
    raise NoValue(reason, str(error))


def read_model(path):
  import iotbx.pdb
  with reading(REASON_MODEL_FILE_UNREADABLE):
    pdb_input = iotbx.pdb.input(file_name=path)
    hierarchy = pdb_input.construct_hierarchy()
  return pdb_input, hierarchy


def first_data_block(path):
  import iotbx.cif
  with reading(REASON_DATA_FILE_UNREADABLE):
    reader = iotbx.cif.reader(file_path=path)
  block_names = list(reader.model().keys())
  if not block_names:
    raise NoValue(REASON_NO_DATA_BLOCK, "the structure-factor file has no data block")
  return reader, block_names[0], len(block_names)


def data_symmetry(reader, block_name):
  """The crystal symmetry the data block states, or None when it states none."""
  with reading(REASON_DATA_FILE_UNREADABLE):
    arrays = reader.as_miller_arrays(data_block_name=block_name)
  if not arrays:
    raise NoValue(REASON_NO_USABLE_DATA, "data block %s has no reflection columns" % block_name)
  return arrays[0].crystal_symmetry()


def working_symmetry(model_symmetry, data_symmetry):
  """The model's crystal symmetry, checked against the data's; the data's when the model has none."""
  def usable(symmetry):
    return (symmetry is not None and symmetry.unit_cell() is not None
            and symmetry.space_group_info() is not None)

  if usable(model_symmetry):
    if usable(data_symmetry) and not model_symmetry.is_similar_symmetry(
        data_symmetry, relative_length_tolerance=0.02, absolute_angle_tolerance=2.0):
      raise NoValue(REASON_SYMMETRY_MISMATCH,
                    "model %s vs data %s" % (model_symmetry, data_symmetry))
    return model_symmetry, "model"
  if usable(data_symmetry):
    return data_symmetry, "data"
  raise NoValue(REASON_NO_CRYSTAL_SYMMETRY, "neither the model nor the data has a unit cell and space group")


# wwPDB's own free-set column. Used when a file has several free-flag columns, which mmtbx will not
# choose between on its own (7A1X has _refln.status and _refln.pdbx_r_free_flag).
WWPDB_FREE_FLAGS_LABEL = "_refln.status"
SEVERAL_FREE_FLAG_ARRAYS = "Multiple equally suitable arrays of R-free flags"
# mmtbx's error when several data arrays tie at its top score (3GAH: merged and anomalous
# amplitudes; 6ONG: merged and anomalous intensities).
SEVERAL_DATA_ARRAYS = "Multiple equally suitable arrays of observed xray data"
# wwPDB's standard columns for merged data, by kind. Used when several merged arrays tie.
WWPDB_DATA_COLUMNS = {"amplitudes": "_refln.F_meas_au", "intensities": "_refln.intensity_meas"}
# Columns that cctbx reads as amplitudes but that hold no measured data: anomalous differences
# and calculated amplitudes (iotbx.cif.builders' observation types, matched as it does, by label
# prefix). The script never offers them as data.
NOT_MEASURED_COLUMNS = ("_refln.pdbx_anom_difference", "_refln.F_calc", "_refln.F-calc",
                        "_refln.Fcalc")


def is_measured(array):
  return not any(label.startswith(NOT_MEASURED_COLUMNS) for label in array.info().labels)


def data_kind(array):
  if array.is_xray_intensity_array():
    return "intensities"
  if array.is_xray_amplitude_array():
    return "amplitudes"
  return None


def tied_data_labels(arrays, ignore_all_zeros):
  """The labels of the data array to use when mmtbx finds several equally suitable ones: of the
  arrays tied at mmtbx's top score, the merged one; if several merged arrays are tied, the one in
  wwPDB's standard column for its kind. NoValue when that leaves no single array."""
  from iotbx import reflection_file_utils
  # The scores mmtbx's own choice uses (reflection_file_server.get_xray_data, whose extra label
  # rules are for phenix MTZ columns, not wwPDB mmCIF).
  scores = reflection_file_utils.get_xray_data_scores(arrays, ignore_all_zeros=ignore_all_zeros)
  top = max(scores)
  tied = [array for array, score in zip(arrays, scores) if score == top]
  chosen = [array for array in tied if not array.anomalous_flag()]
  if len(chosen) > 1:
    chosen = [array for array in chosen
              if WWPDB_DATA_COLUMNS.get(data_kind(array)) in array.info().labels]
  if len(chosen) != 1:
    raise NoValue(REASON_NO_USABLE_DATA, "%s: %s; no single merged one to choose" % (
      SEVERAL_DATA_ARRAYS, "; ".join(array.info().label_string() for array in tied)))
  labels = chosen[0].info().label_string()
  log("%d data arrays tie at mmtbx's top score; using %s" % (len(tied), labels))
  return labels


def extract_data(reader, block_name, symmetry):
  """Amplitudes (intensities through French-Wilson) and free flags, chosen by mmtbx's own rules
  from the block's measured arrays (is_measured). Where mmtbx finds several equally suitable data
  arrays, tied_data_labels chooses; where it finds several equally suitable free-flag columns,
  wwPDB's _refln.status."""
  from iotbx import extract_xtal_data
  from iotbx import reflection_file_utils
  from libtbx.utils import Sorry
  arrays = [array for array in reader.as_miller_arrays(
              data_block_name=block_name, crystal_symmetry=symmetry, force_symmetry=True)
            if is_measured(array)]
  server = reflection_file_utils.reflection_file_server(
    crystal_symmetry=symmetry, force_symmetry=True, miller_arrays=arrays)
  params = extract_xtal_data.data_and_flags_master_params().extract()

  def run():
    return extract_xtal_data.run(
      reflection_file_server=server,
      parameters=params,
      keep_going=True,
      extract_experimental_phases=False,
      force_non_anomalous=True)

  def settle_tie(message):
    """Sets the labels that settle the tie message reports; False when it reports none this
    function settles, or one already settled."""
    if SEVERAL_DATA_ARRAYS in message and params.labels is None:
      params.labels = [tied_data_labels(arrays, params.ignore_all_zeros)]
      return True
    if SEVERAL_FREE_FLAG_ARRAYS in message and params.r_free_flags.label is None:
      params.r_free_flags.label = WWPDB_FREE_FLAGS_LABEL
      return True
    return False

  try:
    # Each tie is settled at most once, so this ends after at most three runs.
    while True:
      try:
        extracted = run()
        break
      except Sorry as error:
        if not settle_tie(str(error)):
          raise
  except Sorry as error:
    raise NoValue(REASON_NO_USABLE_DATA, str(error))
  if extracted.f_obs is None:
    raise NoValue(REASON_NO_USABLE_DATA, "; ".join(extracted.err) or "no amplitudes or intensities")
  return extracted


def structure_of(hierarchy, symmetry, d_min):
  from libtbx.utils import Sorry
  try:
    structure = hierarchy.extract_xray_structure(crystal_symmetry=symmetry)
    structure.scattering_type_registry(table=SCATTERING_TABLE, d_min=d_min)
  except Sorry as error:
    raise NoValue(REASON_UNKNOWN_SCATTERING_TYPE, str(error))
  return structure


def member_structures(hierarchy, symmetry, d_min):
  return [structure_of(member, symmetry, d_min) for _, member in member_hierarchies(hierarchy)]


def atom_counts(hierarchy, hydrogens_removed):
  selection_cache = hierarchy.atom_selection_cache()
  atoms = hierarchy.atoms()
  return {
    "rule": ATOM_RULE,
    "included": atoms.size(),
    "hydrogens_removed": hydrogens_removed,
    "with_altloc": sum(1 for atom in atoms if atom.parent().altloc.strip()),
    "waters": selection_cache.selection("water").count(True),
    "protein": selection_cache.selection("protein").count(True),
    # Ligands and ions: every atom that is not protein, nucleic acid or water.
    "ligands": selection_cache.selection("not (protein or nucleotide or water)").count(True),
    "models_in_file": len(hierarchy.models()),
  }


def crystal_gridding(structure, d_min):
  from cctbx import maptbx
  return maptbx.crystal_gridding(
    unit_cell=structure.unit_cell(),
    d_min=d_min,
    resolution_factor=GRID_RESOLUTION_FACTOR,
    space_group_info=structure.space_group_info(),
    symmetry_flags=maptbx.use_space_group_symmetry)


def map_on_symmetric_grid(fmodel, d_min):
  from cctbx import miller
  coefficients = fmodel.electron_density_map().map_coefficients(
    map_type=MAP_TYPE, fill_missing=FILL_MISSING_REFLECTIONS, isotropize=ISOTROPIZE_MAP)
  gridding = crystal_gridding(fmodel.xray_structure, d_min)
  fft_map = miller.fft_map(crystal_gridding=gridding, fourier_coefficients=coefficients)
  fft_map.apply_sigma_scaling()
  return fft_map.real_map_unpadded(), coefficients.size()


def eds_atom_radius(d_min):
  """wwPDB's (EDS) radius around each atom for per-residue RSCC, from the data's resolution."""
  if d_min < 0.6:
    return 0.7
  if d_min <= 3.0:
    return 0.7 + (d_min - 0.6) / 3.0
  return 0.5 * d_min


def sigma_scaled_fc_map(structure, d_min):
  """The Fc map of the structure's atoms at d_min, on the grid of the whole-model maps."""
  from cctbx import miller
  f_calc = structure.structure_factors(d_min=d_min).f_calc()
  fft_map = miller.fft_map(crystal_gridding=crystal_gridding(structure, d_min), fourier_coefficients=f_calc)
  fft_map.apply_sigma_scaling()
  return fft_map.real_map_unpadded()


def residue_atoms(hierarchy):
  """Each residue's names, altlocs and atom sites, by (author chain, residue number, insertion
  code), in file order. Residue groups with the same key are one residue: in an Ensemble, the
  same residue of every member (the pooled value)."""
  from scitbx.array_family import flex
  residues = collections.OrderedDict()
  for group in hierarchy.residue_groups():
    key = (group.parent().id.strip(), group.resseq_as_int(), group.icode.strip())
    residue = residues.setdefault(key, {"resnames": set(), "altlocs": set(), "sites": flex.vec3_double()})
    residue["resnames"].update(group.unique_resnames())
    residue["altlocs"].update(conformer.altloc for conformer in group.conformers() if conformer.altloc)
    residue["sites"].extend(group.atoms().extract_xyz())
  return residues


def residue_values(map_data, model_map, unit_cell, hierarchy, radius):
  """One row per residue of the hierarchy: its key fields and its correlation of the two maps
  around its atoms."""
  from mmtbx.maps import correlation
  rows = []
  for (chain, resseq, icode), residue in residue_atoms(hierarchy).items():
    value = correlation.from_map_map_atoms(
      map_1=map_data, map_2=model_map, sites_cart=residue["sites"], unit_cell=unit_cell, radius=radius)
    rows.append({
      "chain": chain,
      "resseq": resseq,
      "icode": icode,
      "resnames": sorted(residue["resnames"]),
      "altlocs": sorted(residue["altlocs"]),
      "rscc": round(value, 4),
    })
  return rows


def member_number(model, index):
  """The member's model number (its MODEL serial, pdbx_PDB_model_num); its place in the file,
  counted from 1, when it has none."""
  return int(model.id) if model.id.strip() else index + 1


def member_hierarchies(hierarchy):
  """Each member (MODEL) of the hierarchy as a hierarchy of its own, with its model number."""
  import iotbx.pdb.hierarchy
  for index, model in enumerate(hierarchy.models()):
    member = iotbx.pdb.hierarchy.root()
    member.append_model(model.detached_copy())
    yield member_number(model, index), member


def member_at_full_occupancy(member):
  """A copy of the member with its occupancies rescaled by PER_MEMBER_OCCUPANCY. A member whose
  atoms are all at zero occupancy is copied unchanged."""
  rescaled = member.deep_copy()
  atoms = rescaled.atoms()
  without_altloc = [atom.occ for atom in atoms if not atom.parent().altloc.strip()]
  highest = max(without_altloc) if without_altloc and max(without_altloc) > 0 else max(atoms.extract_occ())
  if highest > 0:
    for atom in atoms:
      atom.set_occ(atom.occ / highest)
  return rescaled


def per_residue(map_data, hierarchy, whole_model, symmetry, d_min):
  """The per-residue values (the module docstring says how) and the parameters that record how.
  "per_member" is set for an Ensemble only; a member with no occupied atom has no rows."""
  radius = eds_atom_radius(d_min)
  unit_cell = whole_model.unit_cell()
  residues = residue_values(map_data, sigma_scaled_fc_map(whole_model, d_min), unit_cell, hierarchy, radius)
  member_count = len(hierarchy.models())
  per_member = None
  if member_count > 1:
    per_member = []
    for number, member in member_hierarchies(hierarchy):
      rescaled = member_at_full_occupancy(member)
      rows = []
      if any(occupancy > 0 for occupancy in rescaled.atoms().extract_occ()):
        member_map = sigma_scaled_fc_map(structure_of(rescaled, symmetry, d_min), d_min)
        rows = residue_values(map_data, member_map, unit_cell, rescaled, radius)
      per_member.append({"model": number, "residues": rows})
  parameters = {
    "method": PER_RESIDUE_METHOD,
    "map": PER_RESIDUE_MAP,
    "model_density": PER_RESIDUE_MODEL_DENSITY,
    "residue": PER_RESIDUE_RESIDUE,
    "mask": {"rule": PER_RESIDUE_MASK, "radius_angstrom": round(radius, 3)},
    "pooling": {"members": member_count, "rule": PER_RESIDUE_POOLING},
    "per_member": None if per_member is None else {
      "occupancy_rule": PER_MEMBER_OCCUPANCY,
      "model_density": PER_MEMBER_MODEL_DENSITY,
      "mask": PER_MEMBER_MASK,
    },
    "residues": len(residues),
  }
  return {"residues": residues, "per_member": per_member}, parameters


def compute(args):
  import mmtbx.utils
  from mmtbx.maps import correlation

  started = time.time()
  pdb_input, hierarchy = read_model(args.model)
  reader, block_name, block_count = first_data_block(args.data)
  symmetry, symmetry_source = working_symmetry(
    pdb_input.crystal_symmetry(), data_symmetry(reader, block_name))

  hydrogens_removed = hierarchy.remove_hd()
  # Selections index atoms by i_seq, which still counts the removed hydrogens.
  hierarchy.atoms().reset_i_seq()
  if hierarchy.atoms().size() == 0:
    raise NoValue(REASON_NO_ATOMS, "the model has no non-hydrogen atoms")

  extracted = extract_data(reader, block_name, symmetry)
  f_obs = extracted.f_obs
  r_free_flags = extracted.r_free_flags
  d_max, d_min = f_obs.d_max_min()

  member_count = len(hierarchy.models())
  if member_count == 0:
    raise NoValue(REASON_NO_ATOMS, "the model file has no MODEL")
  elif member_count == 1:
    structures = [structure_of(hierarchy, symmetry, d_min)]
  elif args.ensemble_mode == ENSEMBLE_MODE_MEMBERS:
    structures = member_structures(hierarchy, symmetry, d_min)
  elif args.ensemble_mode == ENSEMBLE_MODE_SINGLE_STRUCTURE:
    structures = [structure_of(hierarchy, symmetry, d_min)]
  else:
    raise ValueError("unknown --ensemble-mode: %s" % args.ensemble_mode)
  whole_model = structure_of(hierarchy, symmetry, d_min)

  fmodel = mmtbx.utils.fmodel_simple(
    f_obs=f_obs,
    xray_structures=structures,
    scattering_table=SCATTERING_TABLE,
    r_free_flags=r_free_flags,
    skip_twin_detection=True)
  if len(structures) > 1:
    # fmodel_simple builds an ensemble's Fmodel from the members' summed Fcalc and averaged
    # masks, and attaches no structure. Filling missing reflections needs the atoms: those of
    # every member, whose Fcalc is that same sum.
    fmodel.xray_structure = whole_model
  map_data, coefficient_count = map_on_symmetric_grid(fmodel, d_min)

  cc = correlation.five_cc(
    map=map_data,
    xray_structure=whole_model,
    d_min=d_min,
    compute_cc_mask=True,
    compute_cc_volume=False,
    compute_cc_peaks=False)
  residue_rows, per_residue_parameters = per_residue(map_data, hierarchy, whole_model, symmetry, d_min)

  result = identity()
  result.update({
    "status": "ok",
    "value": round(cc.result.cc_mask, 4),
    "parameters": {
      "metric": "CC_mask",
      "map_type": MAP_TYPE,
      "phases": "the model's own Fmodel",
      "model_map": "Fc of the model's atoms at the data's d_min",
      "map_coefficients": {"fill_missing": FILL_MISSING_REFLECTIONS, "isotropize": ISOTROPIZE_MAP,
                           "count": coefficient_count},
      "grid": {"resolution_factor": GRID_RESOLUTION_FACTOR, "n_real": list(map_data.all())},
      "mask": {
        "rule": "mmtbx.maps.correlation.five_cc model mask (mmtbx.masks.mask_from_xray_structure), program defaults",
        "solvent_radius_angstrom": 1.1,
        "shrink_truncation_radius_angstrom": 0.9,
        "point_count": cc.n_nodes_inside,
      },
      "resolution": {"d_min": round(d_min, 4), "d_max": round(d_max, 4)},
      "reflections": {
        "used": f_obs.size(),
        "free_flags": r_free_flags is not None,
        "free_flags_labels": r_free_flags.info().label_string() if r_free_flags is not None else None,
        "free_count": r_free_flags.data().count(True) if r_free_flags is not None else 0,
      },
      "data": {
        "block": block_name,
        "blocks_in_file": block_count,
        "labels": extracted.raw_data.info().label_string(),
        "kind": "intensities" if extracted.raw_data.is_xray_intensity_array() else "amplitudes",
        "french_wilson": bool(extracted.raw_data.is_xray_intensity_array()),
        "crystal_symmetry_from": symmetry_source,
        "space_group": str(symmetry.space_group_info()),
      },
      "fmodel": {
        "bulk_solvent": True,
        "anisotropic_scaling": True,
        "twin_law": None,
        "r_work": round(fmodel.r_work(), 4),
        "r_free": round(fmodel.r_free(), 4) if r_free_flags is not None else None,
      },
      "scattering_table": SCATTERING_TABLE,
      "atoms": atom_counts(hierarchy, hydrogens_removed),
      "ensemble": {
        "members": member_count,
        "mode": args.ensemble_mode if member_count > 1 else None,
      },
      "per_residue": per_residue_parameters,
    },
    "per_residue": residue_rows,
  })
  result["seconds"] = round(time.time() - started, 2)
  # ru_maxrss is in KiB on Linux.
  result["peak_rss_mb"] = round(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024.0, 1)
  return result


def limit_memory(megabytes):
  """Caps the process's address space, so one huge model fails alone instead of taking the pod."""
  limit = megabytes * 1024 * 1024
  resource.setrlimit(resource.RLIMIT_AS, (limit, limit))


def main(argv):
  parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
  parser.add_argument("--version", action="store_true",
                      help="print the cctbx and script versions and exit")
  parser.add_argument("--model", help="coordinate file (PDB or mmCIF)")
  parser.add_argument("--data", help="the entry's structure-factor mmCIF")
  parser.add_argument("--memory-limit-mb", type=int, default=0,
                      help="address-space cap in MiB; 0 means none")
  parser.add_argument("--ensemble-mode", default=ENSEMBLE_MODE_MEMBERS,
                      choices=[ENSEMBLE_MODE_MEMBERS, ENSEMBLE_MODE_SINGLE_STRUCTURE],
                      help="how a file with several MODEL records is scored (pilot comparison only)")
  args = parser.parse_args(argv)
  if args.version:
    result = identity()
  else:
    for name, path in (("--model", args.model), ("--data", args.data)):
      if not path:
        parser.error("%s is required" % name)
      if not os.path.isfile(path):
        parser.error("no such file: %s" % path)
    if args.memory_limit_mb < 0:
      parser.error("--memory-limit-mb must not be negative")
    if args.memory_limit_mb > 0:
      limit_memory(args.memory_limit_mb)
    try:
      result = compute(args)
    except NoValue as no_value:
      result = identity()
      result.update({
        "status": "no_value",
        "reason": no_value.reason,
        "detail": no_value.detail[:2000],
      })
    except MemoryError:
      log("stopped: the run needed more than --memory-limit-mb %d MiB" % args.memory_limit_mb)
      return EXIT_MEMORY_LIMIT
  json.dump(result, sys.stdout, sort_keys=True)
  sys.stdout.write("\n")
  return 0


if __name__ == "__main__":
  sys.exit(main(sys.argv[1:]))

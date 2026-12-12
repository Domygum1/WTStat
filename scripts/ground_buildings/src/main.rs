use std::{collections::HashMap, env, fs::File, path::Path};

use anyhow::{ensure, Context, Result};
use wt_formats::grp::{class_id, GrpPack};
use wt_unpack::{
    collision::{Collision, COLLISION},
    level::Level,
    rendinst::{ResourceIndex, RiModel},
    vehicle,
};

type Bounds = [[f32; 3]; 2];
type Footprint = [[f32; 3]; 8];

fn is_building(name: &str) -> bool {
    [
        "house", "building", "_build", "apartment", "hangar", "warehouse", "_factory",
        "church", "cathedral", "_barn", "_shed", "_garage", "_barrack", "hotel", "school",
        "_shop", "_mill", "farmhouse", "_terminal", "bunker", "_station", "greenhouse",
        "_floor", "mosque", "minaret", "mansion", "_dwelling", "_city_block",
    ]
    .iter()
    .any(|part| name.contains(part))
        && !["debris", "rubble", "wreck", "fence", "chimney", "window", "_door", "_sign"]
            .iter()
            .any(|part| name.contains(part))
}

fn resource_bounds(index: &ResourceIndex, name: &str, class: u32) -> Result<Bounds> {
    let path = index.find(class, name).context("resource not present")?;
    let file = vehicle::map(path)?;
    let pack = GrpPack::parse(&file).map_err(|err| anyhow::anyhow!("{err:?}"))?;
    let resource = pack.find(name, class).context("resource missing from pack")?;
    let data = pack.data(resource);
    Ok(if class == COLLISION {
        Collision::parse(name, data)?.bbox
    } else {
        RiModel::parse(data)?.bbox
    })
}

fn box_corners(transform: [[f32; 3]; 4], [lo, hi]: Bounds) -> Footprint {
    let perimeter = [[lo[0], lo[2]], [hi[0], lo[2]], [hi[0], hi[2]], [lo[0], hi[2]]];
    std::array::from_fn(|corner| {
        let [x, z] = perimeter[corner % 4];
        let y = if corner < 4 { lo[1] } else { hi[1] };
        std::array::from_fn(|axis| {
            transform[3][axis] + x * transform[0][axis]
                + y * transform[1][axis] + z * transform[2][axis]
        })
    })
}

fn main() -> Result<()> {
    let args: Vec<_> = env::args_os().skip(1).collect();
    ensure!(args.len() == 7, "usage: wtstat_ground_buildings GAME LEVEL OUTPUT X0 Z0 X1 Z1");
    let bounds: Vec<f32> = args[3..].iter()
        .map(|v| v.to_str().context("invalid bound")?.parse().map_err(Into::into))
        .collect::<Result<_>>()?;
    ensure!(bounds.iter().all(|v| v.is_finite()) && bounds[0] < bounds[2] && bounds[1] < bounds[3], "invalid map bounds");
    let data = vehicle::map(Path::new(&args[1]))?;
    let level = Level::parse(&data)?;
    let layers = level.rendinst_layers()?;
    let index = ResourceIndex::build(Path::new(&args[0]), &[COLLISION, class_id::REND_INST])?;
    let mut sizes = HashMap::new();
    let mut buildings = Vec::new();
    for layer in layers {
        for instance in layer.instances()? {
            let pool = &layer.pools[instance.pool];
            let [x, _, z] = instance.tm[3];
            if pool.pos_only || !is_building(&pool.name) ||
                !(bounds[0]..=bounds[2]).contains(&x) || !(bounds[1]..=bounds[3]).contains(&z) {
                continue;
            }
            let bbox = sizes.entry(pool.name.clone()).or_insert_with(|| {
                resource_bounds(&index, &format!("{}_collision", pool.name), COLLISION)
                    .or_else(|_| resource_bounds(&index, &pool.name, class_id::REND_INST))
                    .ok()
                    .filter(|[lo, hi]| lo.iter().chain(hi).all(|v| v.is_finite())
                        && (2.0..=160.0).contains(&(hi[0]-lo[0]))
                        && (2.0..=120.0).contains(&(hi[1]-lo[1]))
                        && (2.0..=160.0).contains(&(hi[2]-lo[2])))
            });
            if let Some(bbox) = bbox {
                buildings.push(box_corners(instance.tm, *bbox));
            }
        }
    }
    serde_json::to_writer(File::create(&args[2])?, &buildings)?;
    println!("{} building footprints", buildings.len());
    Ok(())
}

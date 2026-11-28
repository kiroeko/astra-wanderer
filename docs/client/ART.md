# 演武场素材

演武场使用 ImageGen 生成的八方向站姿、人偶和庭院背景。角色设定集用于绘制头像和设计后续动作，四张原图都位于 `client/game/art/`。

| 文件 | 用途 |
| --- | --- |
| [marin-design.png](../../client/game/art/marin-design.png) | 原始设定集。HUD 从左下角取头像。 |
| [marin-directions.png](../../client/game/art/marin-directions.png) | 透明底八方向站姿。切片以双脚落点为中心。[站姿切片与方向名](../../client/game/art/MarinFrames.tres) |
| [sparring-dummy.png](../../client/game/art/sparring-dummy.png) | 透明底演武人偶。[人偶切片](../../client/game/art/DummyFrames.tres) |
| [courtyard.png](../../client/game/art/courtyard.png) | 港湾演武场的地面和外围景物。 |

## 添加走路帧

以设定集和已有站姿作为参考，给一个方向先做一组走路循环，统一画布尺寸和双脚落点。检查小尺寸下的剪影、动作节奏和衣服细节以后，再做其余方向。在 Godot 的 `MarinFrames.tres` 中添加 `walk_s`、`walk_sw`、`walk_w`、`walk_nw`、`walk_n`、`walk_ne`、`walk_e`、`walk_se`。客户端移动时会优先播放对应动画。

第一版用八方向站姿和轻微起伏表现行走。近战挥动、受击闪光和伤害数字由 Godot 根据服务端战斗事件绘制。HUD 的控件和样式分别在 `ArenaHud.tscn` 和 `ArenaTheme.tres` 中编辑。

## 生成提示词

<details>
<summary>玛琳八方向站姿</summary>

Use case: stylized-concept. Asset: transparent 2D Godot RPG playable character sprite sheet. Reference image 1 is the player's original Astra Marin design; preserve the identifiable white naval beret with anchor, silver-lavender hair with braid, dark navy and ivory naval uniform with small gold trim, and crimson ribbon. Turn it into an expressive, clean hand-painted anime chibi sprite with simplified shapes for a character 82 pixels tall on screen. This is an orthographic three-quarter top-down game view, with the camera looking slightly down enough to see the top of the cap and boots. Show the SAME character standing in precisely eight evenly spaced cells of an invisible 4-columns x 2-rows grid. Row 1 from left to right: facing south toward camera, southwest three-quarter, west full profile, northwest rear three-quarter. Row 2: north full back, northeast rear three-quarter, east full profile, southeast front three-quarter. Full body from hat to boots in every cell, same height and feet placement within each cell, large empty gutters, no overlaps. A sheathed short naval sword may be part of the outfit. Genuinely transparent outside each cutout, no floor, shadows, checkerboard, legend, text, grid or ornament. Landscape 3:2 composition. A little painterly color work, crisp readable silhouettes at gameplay size.

</details>

<details>
<summary>港湾演武场</summary>

Use case: stylized-concept. Asset: a text-free background environment for a cozy 2D top-down hand-painted fantasy RPG training arena. Single orthographic broad terrace at a small navy coastal training post, seen from a consistent slightly raised three-quarter camera aimed at the ground. Make the central 75% of the entire image a mostly empty, level, walkable rectangular plaza paved in matte light ivory limestone slabs, with a large faint brass compass rose at world center. Thin gold bands, aged navy inlay, pale green windblown grass and small tufts along the outside edges. A short quiet teal seawater edge and low white pier boundary at the top, coastal vegetation tucked in the peripheral corners, no tall objects on the main floor. Clear late afternoon sun, tactile painterly tile textures, pale mint water and soft blue-green shadows. Rich tasteful game environment art with open middle, perimeter details and a clear playable surface. No characters, no interface, no writing, no horizon, no dramatic perspective, no hard bloom or photorealism. Landscape image, about 3:2.

</details>

<details>
<summary>演武人偶</summary>

Use case: stylized-concept. Asset: single transparent 2D game sprite, a small wooden sparring dummy for a lighthearted seaside naval training courtyard. The reference image is only a guide to the hand-painted game-art finish and the slightly downward orthographic view. Make an original nonhuman training construct with two short padded wooden crossbar arms, a small rounded timber head with a brass navy-blue cap, a round straw torso with an easy-to-read warm red concentric practice target, muted navy cloth, copper straps, and a simple two-foot timber support. Warm beige wood, tan straw, navy, and restrained red. Friendly textured anime RPG style with clear shapes at 80 px height, subtle interior highlights, no realistic violence. One entire front-facing dummy, centered, boots/support end all visible, large transparent margins, absolutely no shadows, floor, backing panel, text, border, or extra objects. Square composition, genuine alpha transparency.

</details>

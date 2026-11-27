using Godot;

namespace Astra.Game;

public partial class ArenaGround : Node2D
{
    [Export] public Texture2D Courtyard { get; set; } = null!;

    public override void _Draw()
    {
        DrawRect(new Rect2(-9600, -9600, 19200, 19200), new Color(0.77f, 0.72f, 0.59f));
        DrawTextureRect(Courtyard, new Rect2(-563, -430, 1372, 915), false);
    }
}

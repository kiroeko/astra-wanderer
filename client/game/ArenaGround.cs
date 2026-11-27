using Godot;

namespace Astra.Game;

public partial class ArenaGround : Node2D
{
    [Export] public Texture2D Courtyard { get; set; } = null!;
    private bool _expedition;

    internal void SetExpedition(bool active)
    {
        _expedition = active;
        QueueRedraw();
    }

    public override void _Draw()
    {
        if (_expedition)
        {
            DrawExpedition();
            return;
        }
        DrawRect(new Rect2(-9600, -9600, 19200, 19200), new Color(0.77f, 0.72f, 0.59f));
        DrawTextureRect(Courtyard, new Rect2(-563, -430, 1372, 915), false);
    }

    private void DrawExpedition()
    {
        var bounds = new Rect2(-2952, -1335, 5904, 2670);
        DrawRect(bounds, new Color(0.63f, 0.72f, 0.47f));
        var shade = new Color(0.41f, 0.55f, 0.35f);
        var random = new System.Random(6753);
        for (var i = 0; i < 95; i++)
        {
            var position = new Vector2(random.Next(-2800, 2800), random.Next(-1200, 1200));
            DrawCircle(position, random.Next(14, 70), shade);
        }
        Vector2[] trail = [new(-2840, 750), new(-1860, 310), new(-1040, 510), new(-620, 110),
            new(0, 0), new(780, 160), new(1430, -210), new(2090, 90), new(2850, -520)];
        DrawPolyline(trail, new Color(0.79f, 0.72f, 0.52f), 88, true);
        DrawTextureRect(Courtyard, new Rect2(-365, -240, 740, 493), false);
        DrawRect(bounds, shade, false, 12);
    }
}

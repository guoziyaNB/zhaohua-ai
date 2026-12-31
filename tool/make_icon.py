"""Regenerate ZhaoHua app artwork from the supplied flower. Requires Pillow."""
from pathlib import Path
from PIL import Image,ImageDraw
import hashlib,json
root=Path(__file__).resolve().parents[1]
mark=Image.open(root/'docs/assets/zhaohua.png').convert('RGBA')
def icon(size,mode='app'):
    bg=Image.new('RGBA',(1024,1024),(19,25,31) if mode not in ('fg','mono') else (0,0,0,0))
    if mode!='bg':
        width=580 if mode in ('fg','mono') else 696
        glyph=mark.resize((width,width),Image.Resampling.LANCZOS)
        if mode=='mono':
            white=Image.new('RGBA',glyph.size,'white');white.putalpha(glyph.getchannel('A'));glyph=white
        bg.alpha_composite(glyph,((1024-width)//2,)*2)
    if mode=='rounded':
        mask=Image.new('L',bg.size);ImageDraw.Draw(mask).rounded_rectangle((0,0,1023,1023),220,fill=255);bg.putalpha(mask)
    pic=bg.resize((size,size),Image.Resampling.LANCZOS)
    return pic if mode in ('fg','mono','rounded') else pic.convert('RGB')
for name,mode in [('icon','app'),('icon_bg','bg'),('icon_fg','fg'),('icon_mono','mono')]:
    icon(1024,mode).save(root/'assets/images'/f'{name}.png')
for folder,pat in [('android/app/src/main/res','*/ic_launcher*.png'),('ios/Runner/Assets.xcassets','AppIcon.appiconset/*.png'),('macos/Runner/Assets.xcassets','AppIcon.appiconset/*.png'),('linux/packaging','*.png')]:
    for p in (root/folder).glob(pat):
        with Image.open(p) as image:size=image.width
        mode={'ic_launcher_background':'bg','ic_launcher_foreground':'fg','ic_launcher_monochrome':'mono'}.get(p.stem,'rounded' if folder.startswith(('macos','linux')) else 'app')
        icon(size,mode).save(p)
icon(256,'rounded').save(root/'windows/runner/resources/app_icon.ico',sizes=[(n,n) for n in (16,24,32,48,64,128,256)])
logo=root/'assets/providers/zhaohua.png';icon(512).save(logo)
p=logo.parent/'SOURCES.json';data=json.loads(p.read_text(encoding='utf8'));data[0]=dict(id='p-zhaohua',website='https://newapi.zhaohua.fun',source='ZhaoHua team poster, traced flower',sha256=hashlib.sha256(logo.read_bytes()).hexdigest(),size=[512,512]);p.write_text(json.dumps(data,ensure_ascii=False,indent=2)+chr(10),encoding='utf8')

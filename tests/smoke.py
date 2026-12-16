import tempfile,subprocess,os,time,requests
from pathlib import Path
a,b=[Path('tests/'+i+'.jpg').read_bytes() for i in '01']
with tempfile.TemporaryDirectory() as d:
 u='http://127.0.0.1:8097'
 def start():
  p=subprocess.Popen([str(Path('yupic').resolve())],cwd=d,env=dict(os.environ,YP_ADMIN='testadmin999999',YP_UPLOAD='testupload999999'));time.sleep(.75);return p
 p=start()
 try:
  s=requests.Session();s.headers['X-YuPic']='1'
  def post(path,**kw):return s.post(u+'/api/'+path,**kw)
  def login(role):assert post('login?role='+role,data='test'+role+'999999').ok
  assert post('list').status_code==401
  login('upload');assert post('list').status_code==401
  assert post('upload',files={'image':('x.png',b'hello')}).status_code==415
  k=post('upload',files={'image':('图.jpg',a)}).json()['id'];url=u+'/i/'+k
  assert requests.get(url).content==a
  login('admin');assert post('list').json()[0]['id']==k
  assert post('replace?id='+k,files={'image':('b.jpg',b)}).ok
  p.terminate();p.wait();p=start();assert requests.get(url).content==b
  login('admin');assert post('delete?id='+k).ok;assert requests.get(url).status_code==404
  print('PASS')
 finally:p.terminate();p.wait()

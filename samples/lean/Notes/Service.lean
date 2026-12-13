import Notes.Store
import Notes.Wire
import Leangage.Service

namespace Notes.Service

open Notes.Kernel Leangage.Service

def run (a : Principal) (s : Snapshot) (c : Command) : Decision (List Write) Reply :=
  decide transition Wire.respond a s c

def loadRun (a : Principal) (rows : Rows) (c : Command) :
    Option (Snapshot × Decision (List Write) Reply) :=
  fromRows Store.load run a rows c

end Notes.Service
